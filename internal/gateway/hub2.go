package gateway

// import (
// 	"bonfire-api/internal/errs"
// 	"bonfire-api/internal/redisx"
// 	"bonfire-api/internal/util"
// 	"context"
// 	"encoding/json"
// 	"errors"
// 	"fmt"
// 	"log/slog"
// 	"sync"
// 	"sync/atomic"
// 	"time"

// 	"github.com/google/uuid"
// 	"github.com/gorilla/websocket"
// )

// // Delivery contract: events are fire-and-forget over Redis pub/sub. A client
// // that is disconnected, or a hub that is between subscriptions, misses events.
// // Clients must treat a (re)connect as a fresh start and refetch state through
// // the bootstrap endpoint rather than expecting replay.

// const (
// 	// registrationBufferLength is the capacity of the register/unregister queues.
// 	registrationBufferLength = 256

// 	// hubOpTimeout bounds each cache call made while (un)registering a client.
// 	hubOpTimeout = 3 * time.Second

// 	// shutdownTimeout bounds the whole hub shutdown.
// 	shutdownTimeout = 5 * time.Second

// 	// clientWaitTimeout bounds how long shutdown waits for client goroutines
// 	// before cleaning the cache anyway.
// 	clientWaitTimeout = 2 * time.Second

// 	// closeCodeSessionReplaced is an application close code (4000-4999 range)
// 	// sent to a connection superseded by a newer one for the same session.
// 	closeCodeSessionReplaced = 4001

// 	closeCodeResync = 4002

// 	// Redis registration is refreshed this often. A quarter of the TTL leaves room
// 	// for two consecutive failures before the key expires.
// 	heartbeatPollInterval = ConnCacheTTL / 4

// 	// Bounds a whole tick, during which registrations wait.
// 	heartbeatTickTimeout = 3 * time.Second

// 	resyncSpread = 5 * time.Second

// 	resubscribeBase = 500 * time.Millisecond
// 	resubscribeMax  = 30 * time.Second
// )

// // ErrHubClosed is returned when a client is offered to a hub that has stopped.
// var ErrHubClosed = errors.New("gateway: hub is closed")

// type clientRegistration struct {
// 	Client   *client
// 	Presence Presence
// }

// type ClientRef struct {
// 	UserID    uuid.UUID
// 	SessionID uuid.UUID
// }

// // CloseDirective tells a hub to close the target sessions instead of
// // delivering a message, e.g. on logout, session revocation, or when a session
// // reconnects through a different node.
// type CloseDirective struct {
// 	Code   int    `json:"code"`
// 	Reason string `json:"reason,omitempty"`
// }

// // Event is the pub/sub envelope delivered to one hub. It carries either a
// // Message to deliver to SessionIDs, or a Close directive for them.
// type Event struct {
// 	SessionIDs []uuid.UUID     `json:"session_ids"`
// 	Message    json.RawMessage `json:"message,omitempty"`
// 	Close      *CloseDirective `json:"close,omitempty"`
// }

// type Hub struct {
// 	id uuid.UUID

// 	registerCh   chan clientRegistration
// 	unregisterCh chan *client

// 	done    chan struct{}
// 	subDone chan struct{}
// 	started atomic.Bool

// 	hubCtx    context.Context
// 	hubCancel context.CancelFunc

// 	clients  map[uuid.UUID]*client
// 	handlers map[string]MessageHandler
// 	mu       sync.RWMutex

// 	service      *Service
// 	errFormatter errs.Formatter
// }

// func NewHub(service *Service) *Hub {
// 	hubCtx, hubCancel := context.WithCancel(context.Background())
// 	return &Hub{
// 		id:           uuid.New(),
// 		registerCh:   make(chan clientRegistration, registrationBufferLength),
// 		unregisterCh: make(chan *client, registrationBufferLength),
// 		done:         make(chan struct{}),
// 		subDone:      make(chan struct{}),
// 		hubCtx:       hubCtx,
// 		hubCancel:    hubCancel,
// 		clients:      make(map[uuid.UUID]*client),
// 		handlers:     make(map[string]MessageHandler),
// 		service:      service,
// 	}
// }

// // NewClient builds a Client whose lifetime is tied to the hub, not
// // the HTTP request that upgraded the connection.
// func (h *Hub) NewClient(userID, sessionID uuid.UUID, conn *websocket.Conn) *client {
// 	return newClient(h.hubCtx, userID, sessionID, h, conn)
// }

// // RegisterClient queues client for registration. If the hub has stopped, the
// // client is closed and ErrHubClosed is returned, so callers never leak a live
// // socket or block forever.
// func (h *Hub) RegisterClient(client *client, presence Presence) error {
// 	select {
// 	case <-h.done:
// 		client.closeWith(websocket.CloseGoingAway, "server shutting down")
// 		return ErrHubClosed
// 	default:
// 	}

// 	select {
// 	case h.registerCh <- clientRegistration{Client: client, Presence: presence}:
// 		return nil
// 	case <-h.done:
// 		client.closeWith(websocket.CloseGoingAway, "server shutting down")
// 		return ErrHubClosed
// 	}
// }

// // UnregisterClient queues client for removal. After shutdown begins it is a
// // no-op, because shutdown removes every client itself.
// func (h *Hub) UnregisterClient(client *client) {
// 	select {
// 	case h.unregisterCh <- client:
// 	case <-h.done:
// 	}
// }

// // registerHandler must be called before Run. It panics on late or duplicate registration.
// func (h *Hub) registerHandler(msgType string, handler MessageHandler) {
// 	if h.started.Load() {
// 		panic("gateway hub: registerHandler called after Run")
// 	}
// 	if _, exists := h.handlers[msgType]; exists {
// 		panic(fmt.Sprintf("gateway hub: handler for %q already registered", msgType))
// 	}
// 	h.handlers[msgType] = handler
// }

// func (h *Hub) GetHandler(msgType string) (MessageHandler, bool) {
// 	handler, ok := h.handlers[msgType]
// 	return handler, ok
// }

// func (h *Hub) heartbeat(ctx context.Context) {
// 	h.mu.RLock()
// 	clients := make([]*client, 0, len(h.clients))
// 	entries := make([]HeartbeatEntry, 0, len(h.clients))
// 	for _, c := range h.clients {
// 		if !c.registered.Load() {
// 			continue
// 		}
// 		clients = append(clients, c)
// 		entries = append(entries, HeartbeatEntry{UserID: c.userID, SessionID: c.sessionID})
// 	}
// 	h.mu.RUnlock()

// 	if len(entries) == 0 {
// 		return
// 	}

// 	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), heartbeatTickTimeout)
// 	defer cancel()

// 	var failed, lost, replaced int
// 	var firstErr error
// 	for i, o := range h.service.Heartbeat(ctx, h.id, entries) {
// 		switch {
// 		case o.Err != nil:
// 			failed++
// 			if firstErr == nil {
// 				firstErr = o.Err
// 			}
// 		case o.Status == HeartbeatLost:
// 			lost++
// 			go clients[i].closeWith(closeCodeResync, "resync")
// 		case o.Status == HeartbeatReplaced:
// 			replaced++
// 			go clients[i].closeWith(closeCodeSessionReplaced, "session replaced")
// 		}
// 	}

// 	if failed > 0 {
// 		slog.WarnContext(ctx, "heartbeat tick had failures",
// 			"hub_id", h.id, "clients", len(entries), "failed", failed, "first_error", firstErr)
// 	}
// 	if lost > 0 || replaced > 0 {
// 		slog.InfoContext(ctx, "heartbeat closed stale connections",
// 			"hub_id", h.id, "lost", lost, "replaced", replaced)
// 	}
// }

// func (h *Hub) heartbeatLoop(ctx context.Context) {
// 	ticker := time.NewTicker(heartbeatPollInterval)
// 	defer ticker.Stop()

// 	for {
// 		select {
// 		case <-ctx.Done():
// 			return
// 		case <-ticker.C:
// 			h.heartbeat(ctx)
// 		}
// 	}
// }

// func (h *Hub) sweepLoop(ctx context.Context) {
// 	ticker := time.NewTicker(sweepPeriod)
// 	defer ticker.Stop()

// 	for {
// 		select {
// 		case <-ctx.Done():
// 			return
// 		case <-ticker.C:
// 			sweepCtx, cancel := context.WithTimeout(ctx, sweepTimeout)
// 			if err := h.service.SweepPresence(sweepCtx); err != nil && ctx.Err() == nil {
// 				slog.WarnContext(ctx, "presence sweep failed", "hub_id", h.id, "error", err)
// 			}
// 			cancel()
// 		}
// 	}
// }

// // Run processes registrations until ctx is canceled, then shuts the hub down.
// // It panics if called more than once.
// //
// // Registration and unregistration are deliberately serialized on this
// // goroutine: the cache scripts only compare hub IDs, so interleaving a
// // session's unregister with its replacement's register could erase the new
// // registration.
// func (h *Hub) Run(ctx context.Context) {
// 	if !h.started.CompareAndSwap(false, true) {
// 		panic("gateway hub: Run called more than once")
// 	}

// 	go h.subscribeLoop(ctx)
// 	go h.heartbeatLoop(ctx)
// 	go h.sweepLoop(ctx)

// 	for {
// 		select {
// 		case <-ctx.Done():
// 			h.shutdown()
// 			return

// 		case reg := <-h.registerCh:
// 			h.registerClient(ctx, reg.Client, reg.Presence)

// 		case client := <-h.unregisterCh:
// 			h.unregisterClient(ctx, client)
// 		}
// 	}
// }

// // ---------------------------------------------------------------------------
// // Event subscription
// // ---------------------------------------------------------------------------

// // subscribeLoop keeps the hub subscribed to its events channel until ctx ends.
// func (h *Hub) subscribeLoop(ctx context.Context) {
// 	defer close(h.subDone)

// 	attempt := 0
// 	for ctx.Err() == nil {
// 		sub, err := h.service.SubscribeToEvents(ctx, h.id)
// 		if err != nil {
// 			if ctx.Err() != nil {
// 				return
// 			}
// 			attempt++
// 			delay := util.Backoff(attempt, resubscribeBase, resubscribeMax)
// 			slog.ErrorContext(ctx, "failed to subscribe to gateway events",
// 				"hub_id", h.id, "attempt", attempt,
// 				"retry_in", delay.Round(time.Millisecond), "error", err)
// 			if !util.SleepCtx(ctx, delay) {
// 				return
// 			}
// 			continue
// 		}

// 		attempt = 0
// 		slog.InfoContext(ctx, "subscribed to gateway events", "hub_id", h.id)

// 		// Clients connected while unsubscribed may have missed events.
// 		h.resyncAll()
// 		h.listen(ctx, sub)

// 		if err := sub.Close(); err != nil && ctx.Err() == nil {
// 			slog.WarnContext(ctx, "failed to close subscription", "hub_id", h.id, "error", err)
// 		}

// 		if !util.SleepCtx(ctx, resubscribeBase) {
// 			return
// 		}
// 	}
// }

// // listen delivers events from sub until ctx is canceled or the subscription closes.
// func (h *Hub) listen(ctx context.Context, sub *redisx.Subscription) {
// 	ch := sub.Channel()

// 	for {
// 		select {
// 		case <-ctx.Done():
// 			return
// 		case msg, ok := <-ch:
// 			if !ok {
// 				if ctx.Err() == nil {
// 					slog.WarnContext(ctx, "gateway hub subscription closed", "hub_id", h.id)
// 				}
// 				return
// 			}
// 			if msg.Gap {
// 				h.resyncAll()
// 				continue
// 			}
// 			h.safelyWriteEvent(ctx, msg.Payload)
// 		}
// 	}
// }

// // resyncAll closes every client so it reconnects and refetches state.
// func (h *Hub) resyncAll() {
// 	h.mu.RLock()
// 	defer h.mu.RUnlock()

// 	for _, c := range h.clients {
// 		time.AfterFunc(util.Jitter(resyncSpread, resyncSpread), func() {
// 			c.closeWith(closeCodeResync, "resync")
// 		})
// 	}
// }
// func (h *Hub) safelyWriteEvent(ctx context.Context, payload string) {
// 	defer func() {
// 		if r := recover(); r != nil {
// 			slog.ErrorContext(ctx, "recovered from panic during gateway hub event write",
// 				"hub_id", h.id,
// 				"error", r,
// 			)
// 		}
// 	}()
// 	h.writeEvent(ctx, payload)
// }

// // writeEvent fans one pub/sub event out to the local sessions it targets.
// // Enqueue never blocks, so holding the read lock here is cheap.
// func (h *Hub) writeEvent(ctx context.Context, payload string) {
// 	var event Event
// 	if err := json.Unmarshal([]byte(payload), &event); err != nil {
// 		slog.ErrorContext(ctx, "failed to unmarshal node event payload", "error", err)
// 		return
// 	}

// 	if len(event.SessionIDs) == 0 {
// 		return
// 	}
// 	if event.Close == nil && len(event.Message) == 0 {
// 		return
// 	}

// 	h.mu.RLock()
// 	defer h.mu.RUnlock()

// 	for _, sessionID := range event.SessionIDs {
// 		client, exists := h.clients[sessionID]
// 		if !exists {
// 			continue
// 		}

// 		if event.Close != nil {
// 			// CloseWith may block briefly writing the close frame; do not hold
// 			// up the fan-out loop.
// 			go client.closeWith(sanitizeCloseCode(event.Close.Code), event.Close.Reason)
// 			continue
// 		}

// 		client.enqueue(event.Message)
// 	}
// }

// // sanitizeCloseCode restricts directive close codes to ones that may legally
// // appear on the wire (RFC 6455 reserves 1005, 1006, and 1015).
// func sanitizeCloseCode(code int) int {
// 	switch {
// 	case code == websocket.CloseNormalClosure,
// 		code == websocket.CloseGoingAway,
// 		code == websocket.ClosePolicyViolation,
// 		code == websocket.CloseInternalServerErr,
// 		code == websocket.CloseServiceRestart,
// 		code == websocket.CloseTryAgainLater:
// 		return code
// 	case code >= 4000 && code <= 4999:
// 		return code
// 	default:
// 		return websocket.ClosePolicyViolation
// 	}
// }

// // ---------------------------------------------------------------------------
// // Registration
// // ---------------------------------------------------------------------------

// func (h *Hub) registerClient(ctx context.Context, client *client, presence Presence) {
// 	if client.ctx.Err() != nil {
// 		return
// 	}

// 	h.setClient(client)

// 	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hubOpTimeout)
// 	defer cancel()

// 	res, err := h.service.RegisterClient(reqCtx, h.id, client.userID, client.sessionID, presence)
// 	if err != nil {
// 		slog.ErrorContext(ctx, "failed to register connection",
// 			"user_id", client.userID, "session_id", client.sessionID, "error", err)
// 		go client.closeWith(closeCodeResync, "resync")
// 		return
// 	}
// 	client.registered.Store(true)

// 	go func() {
// 		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hubOpTimeout)
// 		defer cancel()
// 		h.service.AnnounceRegistration(ctx, client.userID, client.sessionID, res)
// 	}()

// 	slog.InfoContext(ctx, "client connected to gateway hub",
// 		"hub_id", h.id, "user_id", client.userID,
// 		"session_id", client.sessionID, "client_id", client.id)
// }

// // setClient stores client under its session ID. A previous connection for the
// // same session on this hub is closed asynchronously (its close frame write can
// // block, and this runs on the hub loop).
// func (h *Hub) setClient(client *client) {
// 	h.mu.Lock()
// 	old, exists := h.clients[client.sessionID]
// 	h.clients[client.sessionID] = client
// 	h.mu.Unlock()

// 	if exists && old != client {
// 		go old.closeWith(closeCodeSessionReplaced, "session replaced")
// 	}
// }

// func (h *Hub) unregisterClient(ctx context.Context, client *client) {
// 	// Identity check: a connection replaced by a newer one for the same
// 	// session must not touch the cache, or it would erase the new registration.
// 	if removed := h.unsetClient(client); !removed {
// 		return
// 	}

// 	client.close()

// 	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hubOpTimeout)
// 	defer cancel()

// 	if err := h.service.UnregisterClient(reqCtx, h.id, client.userID, client.sessionID); err != nil {
// 		slog.ErrorContext(ctx, "failed to untrack user connection",
// 			"user_id", client.userID,
// 			"session_id", client.sessionID,
// 			"error", err,
// 		)
// 	}

// 	slog.InfoContext(ctx, "client disconnected from gateway",
// 		"node_id", h.id,
// 		"user_id", client.userID,
// 		"session_id", client.sessionID,
// 		"client_id", client.id,
// 	)
// }

// func (h *Hub) unsetClient(client *client) bool {
// 	h.mu.Lock()
// 	defer h.mu.Unlock()

// 	current, exists := h.clients[client.sessionID]
// 	if !exists || current != client {
// 		return false
// 	}

// 	delete(h.clients, client.sessionID)
// 	return true
// }

// // ---------------------------------------------------------------------------
// // Shutdown
// // ---------------------------------------------------------------------------

// // shutdown stops accepting registrations, closes every client, waits briefly
// // for their goroutines, and then removes their cache entries. The cache cleanup
// // comes after the wait so a straggling heartbeat cannot resurrect a session.
// func (h *Hub) shutdown() {
// 	// From here on, RegisterClient and UnregisterClient stop blocking.
// 	close(h.done)

// 	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
// 	defer cancel()

// 	// Clients that were queued but never registered still hold live sockets.
// 	clients := h.drainPending()
// 	clients = append(clients, h.takeClients()...)

// 	closeAll(clients, websocket.CloseGoingAway, "server shutting down")

// 	// The subscription loop exits on its own once the Run context is canceled.
// 	select {
// 	case <-h.subDone:
// 	case <-ctx.Done():
// 		slog.Warn("timed out waiting for hub subscription to stop", "hub_id", h.id)
// 	}

// 	waitCtx, waitCancel := context.WithTimeout(ctx, clientWaitTimeout)
// 	for _, c := range clients {
// 		c.wait(waitCtx)
// 	}
// 	waitCancel()

// 	h.clearCache(ctx, clients)

// 	h.hubCancel()
// }

// // drainPending removes clients that were queued for registration but never
// // processed.
// func (h *Hub) drainPending() []*client {
// 	var pending []*client
// 	for {
// 		select {
// 		case reg := <-h.registerCh:
// 			pending = append(pending, reg.Client)
// 		default:
// 			return pending
// 		}
// 	}
// }

// // takeClients empties the registry and returns what it held.
// func (h *Hub) takeClients() []*client {
// 	h.mu.Lock()
// 	defer h.mu.Unlock()

// 	clients := make([]*client, 0, len(h.clients))
// 	for _, c := range h.clients {
// 		clients = append(clients, c)
// 	}
// 	h.clients = make(map[uuid.UUID]*client)

// 	return clients
// }

// // closeAll closes clients concurrently so a few unresponsive peers cannot
// // consume the shutdown budget one close-frame timeout at a time.
// func closeAll(clients []*client, code int, reason string) {
// 	var wg sync.WaitGroup
// 	for _, c := range clients {
// 		wg.Add(1)
// 		go func() {
// 			defer wg.Done()
// 			c.closeWith(code, reason)
// 		}()
// 	}
// 	wg.Wait()
// }

// func (h *Hub) clearCache(ctx context.Context, clients []*client) {
// 	if len(clients) == 0 {
// 		return
// 	}

// 	refs := make([]ClientRef, len(clients))
// 	for i, c := range clients {
// 		refs[i] = ClientRef{UserID: c.userID, SessionID: c.sessionID}
// 	}

// 	if err := h.service.RemoveBatchClients(ctx, h.id, refs); err != nil {
// 		slog.ErrorContext(ctx, "failed to cleanup hub clients in redis",
// 			"hub_id", h.id,
// 			"error", err,
// 		)
// 	}
// }
