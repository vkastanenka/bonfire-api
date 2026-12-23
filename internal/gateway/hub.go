package gateway

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"bonfire-api/internal/errs"
	"bonfire-api/internal/redisx"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

const (
	registrationBufferLength = 256
	sessionStoreTimeout      = 3 * time.Second
	shutdownTimeout          = 5 * time.Second
	clientWaitTimeout        = 2 * time.Second

	closeCodeSessionReplaced = 4001
	closeCodeResync          = 4002
)

var (
	errHubClosed = errs.Internal("GATEWAY_HUB_CLOSED", "Gateway hub is closed.")
)

type hubSessions interface {
	register(ctx context.Context, hubID, userID, sessionID uuid.UUID, p Presence) (registerResult, error)
	unregister(ctx context.Context, hubID, userID, sessionID uuid.UUID) error
	unregisterAll(ctx context.Context, hubID uuid.UUID, refs []clientRef) error
	heartbeat(ctx context.Context, hubID uuid.UUID, entries []heartbeatEntry) []heartbeatOutcome
}

type hubPresence interface {
	announce(ctx context.Context, userID uuid.UUID, res registerResult)
}

type hubBroadcaster interface {
	CloseSession(ctx context.Context, hubID uuid.UUID, sessionID uuid.UUID, code int, reason string) error
}

type hubHandlers interface {
	get(msgType string) (messageHandler, bool)
	freeze()
}

type pubSub interface {
	Publish(ctx context.Context, messages map[string][]byte) error
	Subscribe(ctx context.Context, channel string) (*redisx.Subscription, error)
}

type registration struct {
	c        *client
	presence Presence
}

// Hub manages client ws connection lifecycles.
type Hub struct {
	id uuid.UUID

	sessions     hubSessions
	presence     hubPresence
	broadcaster  hubBroadcaster
	pubsub       pubSub
	handlers     hubHandlers
	errFormatter errs.Formatter

	register   chan registration
	unregister chan *client

	ctx         context.Context
	cancel      context.CancelFunc
	started     atomic.Bool
	stopping    chan struct{}
	wg          sync.WaitGroup
	workersDone chan struct{}

	mu      sync.RWMutex
	clients map[uuid.UUID]*client

	log *slog.Logger
}

func NewHub(sessions hubSessions, presence hubPresence, broadcaster hubBroadcaster, pubsub pubSub, handlers hubHandlers, errFormatter errs.Formatter) *Hub {
	ctx, cancel := context.WithCancel(context.Background())
	id := uuid.New()
	handlers.freeze()

	return &Hub{
		id:           id,
		sessions:     sessions,
		broadcaster:  broadcaster,
		presence:     presence,
		pubsub:       pubsub,
		handlers:     handlers,
		errFormatter: errFormatter,
		register:     make(chan registration, registrationBufferLength),
		unregister:   make(chan *client, registrationBufferLength),
		ctx:          ctx,
		cancel:       cancel,
		stopping:     make(chan struct{}),
		workersDone:  make(chan struct{}),
		clients:      make(map[uuid.UUID]*client),
		log: slog.With(
			"hub_id", id,
		),
	}
}

func (h *Hub) Run(ctx context.Context) {
	if !h.started.CompareAndSwap(false, true) {
		panic("gateway hub: Run called more than once")
	}

	h.wg.Go(func() { h.subscribeLoop(ctx) })
	h.wg.Go(func() { h.heartbeatLoop(ctx) })

	go func() {
		h.wg.Wait()
		close(h.workersDone)
	}()

	for {
		select {
		case <-ctx.Done():
			h.shutdown()
			return
		case reg := <-h.register:
			h.registerClient(ctx, reg.c, reg.presence)
		case c := <-h.unregister:
			h.unregisterClient(ctx, c)
		}
	}
}

func (h *Hub) newClient(userID, sessionID uuid.UUID, conn *websocket.Conn) *client {
	return newClient(h.ctx, userID, sessionID, h, h.handlers, h.errFormatter, conn)
}

func (h *Hub) queueRegister(c *client, presence Presence) error {
	select {
	case h.register <- registration{c: c, presence: presence}:
	case <-h.stopping:
		return reject(c)
	}

	select {
	case <-h.stopping:
		return reject(c)
	default:
		return nil
	}
}

func reject(c *client) error {
	c.closeWith(websocket.CloseGoingAway, "server shutting down")
	return errHubClosed
}

func (h *Hub) queueUnregister(c *client) {
	select {
	case h.unregister <- c:
	case <-h.stopping:
	}
}

func (h *Hub) registerClient(ctx context.Context, c *client, presence Presence) {
	if c.ctx.Err() != nil {
		return
	}

	h.setClient(c)

	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionStoreTimeout)
	defer cancel()

	res, err := h.sessions.register(reqCtx, h.id, c.userID, c.sessionID, presence)
	if err != nil {
		c.log.ErrorContext(ctx, "failed to register connection", "hub_id", h.id, "error", err)
		go c.closeWith(closeCodeResync, "resync")
		return
	}
	c.registered.Store(true)

	go func() {
		defer func() {
			if r := recover(); r != nil {
				c.log.ErrorContext(ctx, "recovered panic after registration", "panic", r)
			}
		}()

		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionStoreTimeout)
		defer cancel()
		h.closeReplaced(ctx, c, res.prevHubID)
		h.presence.announce(ctx, c.userID, res)
	}()

	c.log.InfoContext(ctx, "client connected to gateway hub", "hub_id", h.id)
}

func (h *Hub) setClient(c *client) {
	h.mu.Lock()
	old, exists := h.clients[c.sessionID]
	h.clients[c.sessionID] = c
	h.mu.Unlock()

	if exists && old != c {
		go old.closeWith(closeCodeSessionReplaced, "session replaced")
	}
}

func (h *Hub) closeReplaced(ctx context.Context, c *client, prevHubID uuid.UUID) {
	if prevHubID == uuid.Nil {
		return
	}
	if err := h.broadcaster.CloseSession(ctx, prevHubID, c.sessionID,
		closeCodeSessionReplaced, "session replaced"); err != nil {
		c.log.ErrorContext(ctx, "failed to close replaced session", "error", err)
	}
}

func (h *Hub) unregisterClient(ctx context.Context, c *client) {
	if !h.unsetClient(c) {
		return
	}

	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionStoreTimeout)
	defer cancel()

	if err := h.sessions.unregister(reqCtx, h.id, c.userID, c.sessionID); err != nil {
		c.log.ErrorContext(ctx, "failed to unregister connection", "hub_id", h.id, "error", err)
	}

	c.log.InfoContext(ctx, "client disconnected from gateway hub", "hub_id", h.id)
}

func (h *Hub) unsetClient(c *client) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.clients[c.sessionID] != c {
		return false
	}
	delete(h.clients, c.sessionID)
	return true
}

func (h *Hub) shutdown() {
	close(h.stopping)

	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	clients := append(h.drainPending(), h.takeClients()...)
	closeAll(clients, websocket.CloseGoingAway, "server shutting down")

	select {
	case <-h.workersDone:
	case <-ctx.Done():
		slog.Warn("timed out waiting for hub workers to stop", "hub_id", h.id)
	}

	waitCtx, waitCancel := context.WithTimeout(ctx, clientWaitTimeout)
	defer waitCancel()
	for _, c := range clients {
		c.wait(waitCtx)
	}

	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), sessionStoreTimeout)
	defer cleanupCancel()

	h.unregisterAll(cleanupCtx, clients)
	h.cancel()
}

func (h *Hub) drainPending() []*client {
	var pending []*client
	for {
		select {
		case reg := <-h.register:
			pending = append(pending, reg.c)
		default:
			return pending
		}
	}
}

func (h *Hub) takeClients() []*client {
	h.mu.Lock()
	defer h.mu.Unlock()

	clients := make([]*client, 0, len(h.clients))
	for _, c := range h.clients {
		clients = append(clients, c)
	}
	clear(h.clients)
	return clients
}

func (h *Hub) unregisterAll(ctx context.Context, clients []*client) {
	if len(clients) == 0 {
		return
	}

	refs := make([]clientRef, len(clients))
	for i, c := range clients {
		refs[i] = clientRef{userID: c.userID, sessionID: c.sessionID}
	}

	if err := h.sessions.unregisterAll(ctx, h.id, refs); err != nil {
		h.log.ErrorContext(ctx, "failed to unregister hub clients", "error", err)
	}
}

func closeAll(clients []*client, code int, reason string) {
	var wg sync.WaitGroup
	for _, c := range clients {
		wg.Go(func() { c.closeWith(code, reason) })
	}
	wg.Wait()
}
