package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"bonfire-api/internal/errs"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

const (
	registrationBufferLength = 256             // Capacity of the register/unregister queues.
	hubOpTimeout             = 3 * time.Second // Per store call during (un)registration.
	shutdownTimeout          = 5 * time.Second // Bounds the whole shutdown.
	clientWaitTimeout        = 2 * time.Second // Wait for client goroutines during shutdown.

	// Application close codes (4000-4999).
	closeCodeSessionReplaced = 4001 // A newer connection took over the session.
	closeCodeResync          = 4002 // Client must reconnect and refetch state.
)

var (
	errHubClosed = errors.New("gateway: hub is closed")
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

type registration struct {
	c        *client
	presence Presence
}

// Hub manages the WebSocket connections on this node.
type Hub struct {
	id uuid.UUID

	sessions     hubSessions
	presence     hubPresence
	broadcaster  hubBroadcaster
	pubsub       pubSub
	errFormatter errs.Formatter

	register   chan registration
	unregister chan *client

	// TODO: Align between client?
	ctx     context.Context
	cancel  context.CancelFunc
	started atomic.Bool
	done    chan struct{} // Closed when shutdown begins.
	subDone chan struct{} // Closed when subscribeLoop exits.

	mu       sync.RWMutex
	clients  map[uuid.UUID]*client // Keyed by session ID; guarded by mu.
	handlers map[string]messageHandler

	log *slog.Logger
}

// NewHub returns a Hub.
func NewHub(sessions hubSessions, presence hubPresence, broadcaster hubBroadcaster, pubsub pubSub, errFormatter errs.Formatter) *Hub {
	ctx, cancel := context.WithCancel(context.Background())
	id := uuid.New()

	return &Hub{
		id:           id,
		sessions:     sessions,
		broadcaster:  broadcaster,
		presence:     presence,
		pubsub:       pubsub,
		errFormatter: errFormatter,
		register:     make(chan registration, registrationBufferLength),
		unregister:   make(chan *client, registrationBufferLength),
		done:         make(chan struct{}),
		subDone:      make(chan struct{}),
		ctx:          ctx,
		cancel:       cancel,
		clients:      make(map[uuid.UUID]*client),
		handlers:     make(map[string]messageHandler),
		log: slog.With(
			"hub_id", id,
		),
	}
}

// Run processes registrations until ctx is canceled, then shuts the hub down.
// It panics if called more than once.
//
// Registration and unregistration are serialized on this goroutine. The store
// only compares hub IDs, so a session's unregister racing its replacement's
// register could erase the new route.
func (h *Hub) Run(ctx context.Context) {
	if !h.started.CompareAndSwap(false, true) {
		panic("gateway hub: Run called more than once")
	}

	go h.subscribeLoop(ctx)
	go h.heartbeatLoop(ctx)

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

// newClient builds a client whose lifetime is tied to the hub.
func (h *Hub) newClient(userID, sessionID uuid.UUID, conn *websocket.Conn) *client {
	return newClient(h.ctx, userID, sessionID, h, conn)
}

// queueRegister queues c for registration. If the hub has stopped, c is
// closed and errHubClosed is returned.
func (h *Hub) queueRegister(c *client, presence Presence) error {
	// Checked first: select picks randomly if the queue also has room.
	select {
	case <-h.done:
		return rejectClient(c)
	default:
	}

	select {
	case h.register <- registration{c: c, presence: presence}:
		return nil
	case <-h.done:
		return rejectClient(c)
	}
}

// rejectClient closes a client offered to a stopped hub.
func rejectClient(c *client) error {
	c.closeWith(websocket.CloseGoingAway, "server shutting down")
	return errHubClosed
}

// queueUnregister queues c for removal. It is a no-op during shutdown.
func (h *Hub) queueUnregister(c *client) {
	select {
	case h.unregister <- c:
	case <-h.done:
	}
}

// registerHandler must be called before Run. It panics on late or duplicate registration.
func (h *Hub) registerHandler(msgType string, handler messageHandler) {
	if h.started.Load() {
		panic("gateway hub: registerHandler called after Run")
	}
	if _, exists := h.handlers[msgType]; exists {
		panic(fmt.Sprintf("gateway hub: handler for %q already registered", msgType))
	}
	h.handlers[msgType] = handler
}

func (h *Hub) getHandler(msgType string) (messageHandler, bool) {
	handler, ok := h.handlers[msgType]
	return handler, ok
}

func (h *Hub) registerClient(ctx context.Context, c *client, presence Presence) {
	if c.ctx.Err() != nil {
		return
	}

	h.setClient(c)

	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hubOpTimeout)
	defer cancel()

	res, err := h.sessions.register(reqCtx, h.id, c.userID, c.sessionID, presence)
	if err != nil {
		c.log.ErrorContext(ctx, "failed to register connection", "hub_id", h.id, "error", err)
		go c.closeWith(closeCodeResync, "resync")
		return
	}
	c.registered.Store(true)

	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hubOpTimeout)
		defer cancel()
		h.closeReplaced(ctx, c, res.prevHubID)
		h.presence.announce(ctx, c.userID, res)
	}()

	c.log.InfoContext(ctx, "client connected to gateway hub", "hub_id", h.id)
}

// setClient stores c under its session ID, closing any connection it replaces.
// The close is asynchronous because it can block and this runs on the hub loop.
func (h *Hub) setClient(c *client) {
	h.mu.Lock()
	old, exists := h.clients[c.sessionID]
	h.clients[c.sessionID] = c
	h.mu.Unlock()

	if exists && old != c {
		go old.closeWith(closeCodeSessionReplaced, "session replaced")
	}
}

// closeReplaced closes the session's old connection on another hub.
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
	// A replaced connection must not erase its replacement's route.
	if !h.unsetClient(c) {
		return
	}

	c.close()

	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hubOpTimeout)
	defer cancel()

	if err := h.sessions.unregister(reqCtx, h.id, c.userID, c.sessionID); err != nil {
		c.log.ErrorContext(ctx, "failed to unregister connection", "hub_id", h.id, "error", err)
	}

	c.log.InfoContext(ctx, "client disconnected from gateway hub", "hub_id", h.id)
}

// unsetClient removes c and reports whether it was the session's current connection.
func (h *Hub) unsetClient(c *client) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.clients[c.sessionID] != c {
		return false
	}
	delete(h.clients, c.sessionID)
	return true
}

// shutdown closes every client, waits briefly for their goroutines, and then
// removes their routes.
func (h *Hub) shutdown() {
	close(h.done) // Unblocks queueRegister and queueUnregister.

	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	// Queued clients that never registered still hold live sockets.
	clients := append(h.drainPending(), h.takeClients()...)
	closeAll(clients, websocket.CloseGoingAway, "server shutting down")

	select {
	case <-h.subDone:
	case <-ctx.Done():
		slog.Warn("timed out waiting for hub subscription to stop", "hub_id", h.id)
	}

	waitCtx, waitCancel := context.WithTimeout(ctx, clientWaitTimeout)
	defer waitCancel()
	for _, c := range clients {
		c.wait(waitCtx)
	}

	h.unregisterAll(ctx, clients)
	h.cancel()
}

// drainPending empties the registration queue.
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

// takeClients empties the registry and returns what it held.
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
		slog.ErrorContext(ctx, "failed to unregister hub clients", "hub_id", h.id, "error", err)
	}
}

// closeAll closes clients concurrently so slow peers don't use up the shutdown budget.
func closeAll(clients []*client, code int, reason string) {
	var wg sync.WaitGroup
	for _, c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.closeWith(code, reason)
		}()
	}
	wg.Wait()
}
