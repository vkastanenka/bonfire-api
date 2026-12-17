package gateway

import (
	"bonfire-api/internal/errs"
	"bonfire-api/internal/redis"
	"bonfire-api/internal/util"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

// Delivery contract: events are fire-and-forget over Redis pub/sub. A client
// that is disconnected, or a hub that is between subscriptions, misses events.
// Clients must treat a (re)connect as a fresh start and refetch state through
// the bootstrap endpoint rather than expecting replay.

// closeCodeSessionReplaced is an application close code (4000-4999 range)
// sent to a connection superseded by a newer one for the same session.
const closeCodeSessionReplaced = 4001

const (
	// registrationBufferLength is the capacity of the register/unregister queues.
	registrationBufferLength = 256

	// hubOpTimeout bounds each cache call made while (un)registering a client.
	hubOpTimeout = 3 * time.Second

	// shutdownTimeout bounds the whole hub shutdown.
	shutdownTimeout = 5 * time.Second

	// clientWaitTimeout bounds how long shutdown waits for client goroutines
	// before cleaning the cache anyway.
	clientWaitTimeout = 2 * time.Second

	resubscribeBase = 500 * time.Millisecond
	resubscribeMax  = 30 * time.Second
)

// ErrHubClosed is returned when a client is offered to a hub that has stopped.
var ErrHubClosed = errors.New("gateway: hub is closed")

type ClientRegistration struct {
	Client   *Client
	Presence Presence
}

// CloseDirective tells a hub to close the target sessions instead of
// delivering a message, e.g. on logout, session revocation, or when a session
// reconnects through a different node.
type CloseDirective struct {
	Code   int    `json:"code"`
	Reason string `json:"reason,omitempty"`
}

// Event is the pub/sub envelope delivered to one hub. It carries either a
// Message to deliver to SessionIDs, or a Close directive for them.
type Event struct {
	SessionIDs []uuid.UUID     `json:"session_ids"`
	Message    json.RawMessage `json:"message,omitempty"`
	Close      *CloseDirective `json:"close,omitempty"`
}

type Hub struct {
	id uuid.UUID

	registerCh   chan ClientRegistration
	unregisterCh chan *Client

	// done is closed when Run begins shutting down. Everything that would
	// otherwise block on the register/unregister queues selects on it.
	done chan struct{}
	// subDone is closed when the subscription loop exits.
	subDone chan struct{}
	started atomic.Bool

	// lifeCtx is the parent of every client context. It is canceled when the
	// hub shuts down, as a backstop to the explicit client closes.
	lifeCtx    context.Context
	lifeCancel context.CancelFunc

	clients  map[uuid.UUID]*Client
	handlers map[string]MessageHandler
	mu       sync.RWMutex

	service      *Service
	errFormatter errs.Formatter
}

func NewHub(service *Service) *Hub {
	lifeCtx, lifeCancel := context.WithCancel(context.Background())

	return &Hub{
		id:           uuid.New(),
		registerCh:   make(chan ClientRegistration, registrationBufferLength),
		unregisterCh: make(chan *Client, registrationBufferLength),
		done:         make(chan struct{}),
		subDone:      make(chan struct{}),
		lifeCtx:      lifeCtx,
		lifeCancel:   lifeCancel,
		clients:      make(map[uuid.UUID]*Client),
		handlers:     make(map[string]MessageHandler),
		service:      service,
	}
}

func (h *Hub) ID() uuid.UUID {
	return h.id
}

// Done is closed once the hub has begun shutting down.
func (h *Hub) Done() <-chan struct{} {
	return h.done
}

// NewClient builds a Client whose lifetime is tied to the hub rather than to
// the HTTP request that upgraded the connection.
func (h *Hub) NewClient(userID, sessionID uuid.UUID, conn *websocket.Conn) *Client {
	return NewClient(h.lifeCtx, userID, sessionID, h, conn)
}

// RegisterClient queues client for registration. If the hub has stopped, the
// client is closed and ErrHubClosed is returned, so callers never leak a live
// socket or block forever.
func (h *Hub) RegisterClient(client *Client, presence Presence) error {
	select {
	case <-h.done:
		client.CloseWith(websocket.CloseGoingAway, "server shutting down")
		return ErrHubClosed
	default:
	}

	select {
	case h.registerCh <- ClientRegistration{Client: client, Presence: presence}:
		return nil
	case <-h.done:
		client.CloseWith(websocket.CloseGoingAway, "server shutting down")
		return ErrHubClosed
	}
}

// UnregisterClient queues client for removal. After shutdown begins it is a
// no-op, because shutdown removes every client itself.
func (h *Hub) UnregisterClient(client *Client) {
	select {
	case h.unregisterCh <- client:
	case <-h.done:
	}
}

func (h *Hub) RegisterHandler(msgType string, handler MessageHandler) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.handlers[msgType] = handler
}

func (h *Hub) GetHandler(msgType string) (MessageHandler, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	handler, exists := h.handlers[msgType]
	return handler, exists
}

// heartbeat refreshes a client's registration in the shared cache.
func (h *Hub) heartbeat(ctx context.Context, c *Client) error {
	return h.service.Heartbeat(ctx, h.id, c.UserID, c.SessionID)
}

// Run processes registrations until ctx is canceled, then shuts the hub down.
// It panics if called more than once.
//
// Registration and unregistration are deliberately serialized on this
// goroutine: the cache scripts only compare hub IDs, so interleaving a
// session's unregister with its replacement's register could erase the new
// registration.
func (h *Hub) Run(ctx context.Context) {
	if !h.started.CompareAndSwap(false, true) {
		panic("gateway hub: Run called more than once")
	}

	go h.subscribeLoop(ctx)

	for {
		select {
		case <-ctx.Done():
			h.shutdown()
			return

		case reg := <-h.registerCh:
			h.registerClient(ctx, reg.Client, reg.Presence)

		case client := <-h.unregisterCh:
			h.unregisterClient(ctx, client)
		}
	}
}

// ---------------------------------------------------------------------------
// Event subscription
// ---------------------------------------------------------------------------

// subscribeLoop keeps this hub subscribed to its Redis channel, resubscribing
// with backoff after a failure or a closed subscription. Events published
// while it is between subscriptions are lost (see the delivery contract).
func (h *Hub) subscribeLoop(ctx context.Context) {
	defer close(h.subDone)

	attempt := 0
	for ctx.Err() == nil {
		sub, err := h.service.SubscribeToEvents(ctx, h.id)
		if err != nil {
			attempt++
			delay := util.Backoff(attempt, resubscribeBase, resubscribeMax)
			if ctx.Err() == nil {
				slog.ErrorContext(ctx, "failed to subscribe to redis gateway events channel",
					"hub_id", h.id,
					"attempt", attempt,
					"retry_in", delay.Round(time.Millisecond),
					"error", err,
				)
			}
			if !util.SleepCtx(ctx, delay) {
				return
			}
			continue
		}

		attempt = 0
		slog.InfoContext(ctx, "subscribed to node event stream", "hub_id", h.id)

		h.listen(ctx, sub)

		if err := sub.Unsubscribe(); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "failed to unsubscribe hub from redis",
				"hub_id", h.id,
				"error", err,
			)
		}

		// Avoid a hot loop if the subscription closes immediately.
		if !util.SleepCtx(ctx, resubscribeBase) {
			return
		}
	}
}

// listen delivers events from sub until ctx is canceled or the subscription closes.
func (h *Hub) listen(ctx context.Context, sub *redis.Subscription) {
	ch := sub.Channel()

	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch:
			if !ok {
				if ctx.Err() == nil {
					slog.WarnContext(ctx, "gateway hub subscription closed", "hub_id", h.id)
				}
				return
			}
			h.safelyWriteEvent(ctx, msg.Payload)
		}
	}
}

func (h *Hub) safelyWriteEvent(ctx context.Context, payload string) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "recovered from panic during gateway hub event write",
				"hub_id", h.id,
				"error", r,
			)
		}
	}()
	h.writeEvent(ctx, payload)
}

// writeEvent fans one pub/sub event out to the local sessions it targets.
// Enqueue never blocks, so holding the read lock here is cheap.
func (h *Hub) writeEvent(ctx context.Context, payload string) {
	var event Event
	if err := json.Unmarshal([]byte(payload), &event); err != nil {
		slog.ErrorContext(ctx, "failed to unmarshal node event payload", "error", err)
		return
	}

	if len(event.SessionIDs) == 0 {
		return
	}
	if event.Close == nil && len(event.Message) == 0 {
		return
	}

	h.mu.RLock()
	defer h.mu.RUnlock()

	for _, sessionID := range event.SessionIDs {
		client, exists := h.clients[sessionID]
		if !exists {
			continue
		}

		if event.Close != nil {
			// CloseWith may block briefly writing the close frame; do not hold
			// up the fan-out loop.
			go client.CloseWith(sanitizeCloseCode(event.Close.Code), event.Close.Reason)
			continue
		}

		client.Enqueue(event.Message)
	}
}

// sanitizeCloseCode restricts directive close codes to ones that may legally
// appear on the wire (RFC 6455 reserves 1005, 1006, and 1015).
func sanitizeCloseCode(code int) int {
	switch {
	case code == websocket.CloseNormalClosure,
		code == websocket.CloseGoingAway,
		code == websocket.ClosePolicyViolation,
		code == websocket.CloseInternalServerErr,
		code == websocket.CloseServiceRestart,
		code == websocket.CloseTryAgainLater:
		return code
	case code >= 4000 && code <= 4999:
		return code
	default:
		return websocket.ClosePolicyViolation
	}
}

// ---------------------------------------------------------------------------
// Registration
// ---------------------------------------------------------------------------

func (h *Hub) registerClient(ctx context.Context, client *Client, presence Presence) {
	h.setClient(client)

	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hubOpTimeout)
	defer cancel()

	if err := h.service.RegisterClient(reqCtx, h.id, client.UserID, client.SessionID, presence); err != nil {
		slog.ErrorContext(ctx, "failed to track user connection",
			"user_id", client.UserID,
			"session_id", client.SessionID,
			"error", err,
		)
	}

	slog.InfoContext(ctx, "client connected to gateway hub",
		"node_id", h.id,
		"user_id", client.UserID,
		"session_id", client.SessionID,
		"client_id", client.ID,
	)
}

// setClient stores client under its session ID. A previous connection for the
// same session on this hub is closed asynchronously (its close frame write can
// block, and this runs on the hub loop).
func (h *Hub) setClient(client *Client) {
	h.mu.Lock()
	old, exists := h.clients[client.SessionID]
	h.clients[client.SessionID] = client
	h.mu.Unlock()

	if exists && old != client {
		go old.CloseWith(closeCodeSessionReplaced, "session replaced")
	}
}

func (h *Hub) unregisterClient(ctx context.Context, client *Client) {
	// Identity check: a connection replaced by a newer one for the same
	// session must not touch the cache, or it would erase the new registration.
	if removed := h.unsetClient(client); !removed {
		return
	}

	client.Close()

	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hubOpTimeout)
	defer cancel()

	// Let any in-flight heartbeat land first; otherwise it could re-add the
	// session after we remove it.
	client.waitHeartbeatStopped(reqCtx)

	if err := h.service.UnregisterClient(reqCtx, h.id, client.UserID, client.SessionID); err != nil {
		slog.ErrorContext(ctx, "failed to untrack user connection",
			"user_id", client.UserID,
			"session_id", client.SessionID,
			"error", err,
		)
	}

	slog.InfoContext(ctx, "client disconnected from gateway",
		"node_id", h.id,
		"user_id", client.UserID,
		"session_id", client.SessionID,
		"client_id", client.ID,
	)
}

func (h *Hub) unsetClient(client *Client) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	current, exists := h.clients[client.SessionID]
	if !exists || current != client {
		return false
	}

	delete(h.clients, client.SessionID)
	return true
}

// ---------------------------------------------------------------------------
// Shutdown
// ---------------------------------------------------------------------------

// shutdown stops accepting registrations, closes every client, waits briefly
// for their goroutines, and then removes their cache entries. The cache cleanup
// comes after the wait so a straggling heartbeat cannot resurrect a session.
func (h *Hub) shutdown() {
	// From here on, RegisterClient and UnregisterClient stop blocking.
	close(h.done)

	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	// Clients that were queued but never registered still hold live sockets.
	clients := h.drainPending()
	clients = append(clients, h.takeClients()...)

	closeAll(clients, websocket.CloseGoingAway, "server shutting down")

	// The subscription loop exits on its own once the Run context is canceled.
	select {
	case <-h.subDone:
	case <-ctx.Done():
		slog.Warn("timed out waiting for hub subscription to stop", "hub_id", h.id)
	}

	waitCtx, waitCancel := context.WithTimeout(ctx, clientWaitTimeout)
	for _, c := range clients {
		c.Wait(waitCtx)
	}
	waitCancel()

	h.clearCache(ctx, clients)

	h.lifeCancel()
}

// drainPending removes clients that were queued for registration but never
// processed.
func (h *Hub) drainPending() []*Client {
	var pending []*Client
	for {
		select {
		case reg := <-h.registerCh:
			pending = append(pending, reg.Client)
		default:
			return pending
		}
	}
}

// takeClients empties the registry and returns what it held.
func (h *Hub) takeClients() []*Client {
	h.mu.Lock()
	defer h.mu.Unlock()

	clients := make([]*Client, 0, len(h.clients))
	for _, c := range h.clients {
		clients = append(clients, c)
	}
	h.clients = make(map[uuid.UUID]*Client)

	return clients
}

// closeAll closes clients concurrently so a few unresponsive peers cannot
// consume the shutdown budget one close-frame timeout at a time.
func closeAll(clients []*Client, code int, reason string) {
	var wg sync.WaitGroup
	for _, c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.CloseWith(code, reason)
		}()
	}
	wg.Wait()
}

func (h *Hub) clearCache(ctx context.Context, clients []*Client) {
	if len(clients) == 0 {
		return
	}

	refs := make([]ClientRef, len(clients))
	for i, c := range clients {
		refs[i] = ClientRef{UserID: c.UserID, SessionID: c.SessionID}
	}

	if err := h.service.RemoveBatchClients(ctx, h.id, refs); err != nil {
		slog.ErrorContext(ctx, "failed to cleanup hub clients in redis",
			"hub_id", h.id,
			"error", err,
		)
	}
}
