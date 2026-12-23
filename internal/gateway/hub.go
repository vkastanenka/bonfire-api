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
	shardCount        = 8
	shardBufferLength = 64

	sessionStoreTimeout = 2 * time.Second
	shutdownTimeout     = 5 * time.Second
	clientTimeout       = 2 * time.Second

	closeCodeSessionReplaced = 4001
	closeCodeResync          = 4002
)

var errHubClosed = errs.Internal("GATEWAY_HUB_CLOSED", "Gateway hub is closed.")

type (
	hubSessions interface {
		register(ctx context.Context, hubID, userID, sessionID uuid.UUID, p Presence) (registerResult, error)
		unregister(ctx context.Context, hubID, userID, sessionID uuid.UUID) error
		unregisterAll(ctx context.Context, hubID uuid.UUID, refs []clientRef) error
		heartbeat(ctx context.Context, hubID uuid.UUID, entries []clientRef) []heartbeatOutcome
	}

	hubPresence interface {
		announce(ctx context.Context, userID uuid.UUID, res registerResult)
	}

	hubBroadcaster interface {
		CloseSession(ctx context.Context, hubID uuid.UUID, sessionID uuid.UUID, code int, reason string) error
	}

	hubHandlers interface {
		get(msgType string) (messageHandler, bool)
		freeze()
	}

	pubSub interface {
		Publish(ctx context.Context, messages map[string][]byte) error
		Subscribe(ctx context.Context, channel string) (*redisx.Subscription, error)
	}

	sessionOp struct {
		c        *client
		presence Presence
		remove   bool
	}
)

// Hub manages client WebSocket connection lifecycles.
type Hub struct {
	id uuid.UUID

	sessions     hubSessions
	presence     hubPresence
	broadcaster  hubBroadcaster
	pubsub       pubSub
	handlers     hubHandlers
	errFormatter errs.Formatter

	shards  [shardCount]chan sessionOp
	shardWG sync.WaitGroup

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

func NewHub(
	sessions hubSessions,
	presence hubPresence,
	broadcaster hubBroadcaster,
	pubsub pubSub,
	handlers hubHandlers,
	errFormatter errs.Formatter,
) *Hub {
	ctx, cancel := context.WithCancel(context.Background())
	id := uuid.New()
	handlers.freeze()

	h := &Hub{
		id:           id,
		sessions:     sessions,
		presence:     presence,
		broadcaster:  broadcaster,
		pubsub:       pubsub,
		handlers:     handlers,
		errFormatter: errFormatter,
		ctx:          ctx,
		cancel:       cancel,
		stopping:     make(chan struct{}),
		workersDone:  make(chan struct{}),
		clients:      make(map[uuid.UUID]*client),
		log:          slog.With("hub_id", id),
	}

	for i := range h.shards {
		h.shards[i] = make(chan sessionOp, shardBufferLength)
	}

	return h
}

func (h *Hub) Run(ctx context.Context) {
	if !h.started.CompareAndSwap(false, true) {
		panic("gateway hub: Run called more than once")
	}

	h.startWorkers(ctx)
	h.startShards(ctx)

	<-ctx.Done()
	h.shutdown()
}

func (h *Hub) startWorkers(ctx context.Context) {
	h.wg.Go(func() { h.subscribeWorker(ctx) })
	h.wg.Go(func() { h.heartbeatWorker(ctx) })

	go func() {
		h.wg.Wait()
		close(h.workersDone)
	}()
}

func (h *Hub) startShards(ctx context.Context) {
	for _, ops := range h.shards {
		h.shardWG.Go(func() { h.runShard(ctx, ops) })
	}
}

func (h *Hub) newClient(userID, sessionID uuid.UUID, conn *websocket.Conn) *client {
	return newClient(h.ctx, userID, sessionID, h, h.handlers, h.errFormatter, conn)
}

func (h *Hub) queueRegister(c *client, presence Presence) error {
	select {
	case h.queueFor(c.sessionID) <- sessionOp{c: c, presence: presence}:
	case <-h.stopping:
		return rejectClient(c)
	}

	select {
	case <-h.stopping:
		return rejectClient(c)
	default:
		return nil
	}
}

func (h *Hub) queueUnregister(c *client) {
	select {
	case h.queueFor(c.sessionID) <- sessionOp{c: c, remove: true}:
	case <-h.stopping:
	}
}

func (h *Hub) queueFor(sessionID uuid.UUID) chan sessionOp {
	return h.shards[sessionID[15]%shardCount]
}

func rejectClient(c *client) error {
	c.closeWith(websocket.CloseGoingAway, "server shutting down")
	return errHubClosed
}

func (h *Hub) runShard(ctx context.Context, ops <-chan sessionOp) {
	for {
		select {
		case <-ctx.Done():
			return
		case op := <-ops:
			if op.remove {
				h.disconnectClient(ctx, op.c)
			} else {
				h.connectClient(ctx, op.c, op.presence)
			}
		}
	}
}

func (h *Hub) connectClient(ctx context.Context, c *client, presence Presence) {
	if c.ctx.Err() != nil {
		return
	}

	h.setClient(c)

	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionStoreTimeout)
	defer cancel()

	res, err := h.sessions.register(reqCtx, h.id, c.userID, c.sessionID, presence)
	if err != nil {
		c.log.ErrorContext(reqCtx, "failed to register connection", "error", err)
		go c.closeWith(closeCodeResync, "resync")
		return
	}

	c.register()

	h.shardWG.Go(func() { h.finishRegistration(ctx, c, res) })

	c.log.InfoContext(reqCtx, "client connected to gateway hub")
}

func (h *Hub) finishRegistration(parentCtx context.Context, c *client, res registerResult) {
	defer func() {
		if r := recover(); r != nil {
			c.log.ErrorContext(context.WithoutCancel(parentCtx), "recovered panic after registration", "panic", r)
		}
	}()

	postCtx, cancel := context.WithTimeout(context.WithoutCancel(parentCtx), sessionStoreTimeout)
	defer cancel()

	h.closeReplaced(postCtx, c, res.prevHubID)
	h.presence.announce(postCtx, c.userID, res)
}

func (h *Hub) disconnectClient(ctx context.Context, c *client) {
	if !h.unsetClient(c) {
		return
	}

	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionStoreTimeout)
	defer cancel()

	if err := h.sessions.unregister(reqCtx, h.id, c.userID, c.sessionID); err != nil {
		c.log.ErrorContext(reqCtx, "failed to unregister connection", "error", err)
	}

	c.log.InfoContext(reqCtx, "client disconnected from gateway hub")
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

func (h *Hub) unsetClient(c *client) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.clients[c.sessionID] != c {
		return false
	}
	delete(h.clients, c.sessionID)
	return true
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

func (h *Hub) shutdown() {
	close(h.stopping)
	h.shardWG.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	clients := h.collectShutdownClients()
	closeAll(clients, websocket.CloseGoingAway, "server shutting down")

	select {
	case <-h.workersDone:
	case <-ctx.Done():
		h.log.Warn("timed out waiting for hub workers to stop")
	}

	waitCtx, waitCancel := context.WithTimeout(ctx, clientTimeout)
	defer waitCancel()
	for _, c := range clients {
		c.wait(waitCtx)
	}

	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), sessionStoreTimeout)
	defer cleanupCancel()

	h.unregisterAll(cleanupCtx, clients)
	h.cancel()
}

func (h *Hub) collectShutdownClients() []*client {
	seen := make(map[uuid.UUID]struct{})
	var clients []*client

	add := func(c *client) {
		if c == nil {
			return
		}
		if _, ok := seen[c.sessionID]; ok {
			return
		}
		seen[c.sessionID] = struct{}{}
		clients = append(clients, c)
	}

	for _, c := range h.drainPending() {
		add(c)
	}
	for _, c := range h.takeClients() {
		add(c)
	}
	return clients
}

func (h *Hub) drainPending() []*client {
	var pending []*client
	for _, ops := range h.shards {
		for len(ops) > 0 {
			if op := <-ops; !op.remove {
				pending = append(pending, op.c)
			}
		}
	}
	return pending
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
