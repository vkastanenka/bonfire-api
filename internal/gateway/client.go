package gateway

import (
	"context"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"bonfire-api/internal/errs"
	"bonfire-api/internal/util"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"golang.org/x/time/rate"
)

const (
	closeWriteWait       = time.Second
	maxCloseReasonLength = 123
)

type (
	clientHub interface {
		queueUnregister(c *client)
	}

	clientHandlers interface {
		get(msgType string) (messageHandler, bool)
	}
)

// client manages a single active WebSocket connection.
type client struct {
	id        uuid.UUID
	userID    uuid.UUID
	sessionID uuid.UUID

	hub          clientHub
	handlers     clientHandlers
	errFormatter errs.Formatter

	conn *websocket.Conn

	inbound  chan inboundFrame
	outbound chan []byte

	ctx       context.Context
	cancel    context.CancelFunc
	started   atomic.Bool
	closing   atomic.Bool
	closeOnce sync.Once
	wg        sync.WaitGroup
	ready     chan struct{}
	done      chan struct{}

	registered atomic.Bool
	limiter    *rate.Limiter
	strikes    int

	log *slog.Logger
}

func newClient(
	ctx context.Context,
	userID, sessionID uuid.UUID,
	hub clientHub,
	handlers clientHandlers,
	errFormatter errs.Formatter,
	conn *websocket.Conn,
) *client {
	ctx, cancel := context.WithCancel(ctx)
	id := uuid.New()

	return &client{
		id:           id,
		userID:       userID,
		sessionID:    sessionID,
		hub:          hub,
		handlers:     handlers,
		errFormatter: errFormatter,
		conn:         conn,
		inbound:      make(chan inboundFrame, inboundBufferLength),
		outbound:     make(chan []byte, outboundBufferLength),
		ctx:          ctx,
		cancel:       cancel,
		ready:        make(chan struct{}),
		done:         make(chan struct{}),
		limiter:      rate.NewLimiter(inboundRate, inboundBurst),
		log: slog.With(
			"client_id", id,
			"user_id", userID,
			"session_id", sessionID,
		),
	}
}

func (c *client) run() {
	if !c.started.CompareAndSwap(false, true) {
		return
	}
	defer close(c.done)

	c.wg.Go(func() { c.runGuarded("write pump", c.writePump) })
	c.wg.Go(func() { c.runGuarded("handler worker", c.handlerWorker) })

	c.runGuarded("read pump", c.readPump)
	c.hub.queueUnregister(c)
	c.wg.Wait()
}

func (c *client) wait(ctx context.Context) {
	if !c.started.Load() {
		return
	}

	select {
	case <-c.done:
	case <-ctx.Done():
	}
}

func (c *client) register() {
	if !c.registered.CompareAndSwap(false, true) {
		return
	}

	frame, err := encodeMessage(msgReady, "", struct{}{})
	if err != nil {
		c.log.ErrorContext(c.ctx, "failed to encode ready frame", "error", err)
		go c.closeWith(websocket.CloseInternalServerErr, "internal error")
		return
	}
	c.enqueue(frame)
	close(c.ready)
}

func (c *client) close() {
	c.closeWith(websocket.CloseNormalClosure, "")
}

func (c *client) closeWith(code int, reason string) {
	c.closeOnce.Do(func() {
		c.closing.Store(true)
		c.cancel()

		if len(reason) > maxCloseReasonLength {
			reason = strings.ToValidUTF8(reason[:maxCloseReasonLength], "")
		}

		frame := websocket.FormatCloseMessage(code, reason)
		if err := c.conn.WriteControl(websocket.CloseMessage, frame, time.Now().Add(closeWriteWait)); err != nil {
			c.log.DebugContext(c.ctx, "failed to write websocket close frame", "error", err)
		}

		if err := c.conn.Close(); err != nil {
			c.log.DebugContext(c.ctx, "failed to close websocket connection cleanly", "error", err)
		}
	})
}

func (c *client) scheduleResync() {
	time.AfterFunc(util.Jitter(resyncSpread, resyncSpread), func() {
		c.closeWith(closeCodeResync, "resync")
	})
}

func (c *client) runGuarded(name string, fn func()) {
	defer c.close()
	defer c.recoverPanic(name)
	fn()
}

func (c *client) recoverPanic(name string) {
	r := recover()
	if r == nil {
		return
	}
	c.log.ErrorContext(c.ctx, "recovered panic in websocket goroutine",
		"goroutine", name, "panic", r, "stack", string(debug.Stack()))
	c.closeWith(websocket.CloseInternalServerErr, "internal error")
}

func (c *client) logIOError(msg string, err error, attrs ...any) {
	level := slog.LevelWarn
	if c.ctx.Err() != nil {
		level = slog.LevelDebug
	}
	c.log.Log(c.ctx, level, msg, append(attrs, "error", err)...)
}

func (c *client) logReadError(err error) {
	level := slog.LevelDebug
	if c.ctx.Err() == nil && websocket.IsUnexpectedCloseError(err,
		websocket.CloseNormalClosure,
		websocket.CloseGoingAway,
		websocket.CloseNoStatusReceived,
		websocket.CloseAbnormalClosure,
	) {
		level = slog.LevelWarn
	}

	c.log.Log(c.ctx, level, "websocket read ended",
		"error", err,
	)
}
