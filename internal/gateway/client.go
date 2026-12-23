package gateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"golang.org/x/time/rate"

	"bonfire-api/internal/errs"
)

const (
	writeWait      = 10 * time.Second
	closeWriteWait = time.Second
	pongWait       = 60 * time.Second
	pingInterval   = pongWait / 2

	maxMessageSize     = 4096
	maxRequestIDLength = 64
	maxTypeLength      = 128

	outboundBufferLength = 256

	inboundRate  rate.Limit = 10
	inboundBurst            = 30

	inboundBufferLength = inboundBurst

	handlerTimeout       = 5 * time.Second
	maxProtocolStrikes   = 10
	maxCloseReasonLength = 123
)

var (
	errInvalidRequestID = errs.InvalidArgument("INVALID_REQUEST_ID", "Request ID is too long.")
	errInvalidFrame     = errs.InvalidArgument("INVALID_FRAME", "Frame is not valid JSON.")
	errMissingType      = errs.InvalidArgument("MISSING_TYPE", "Frame is missing its type.")
	errUnknownType      = errs.InvalidArgument("UNKNOWN_TYPE", "Unknown frame type.")
	errBusy             = errs.Unavailable("SERVER_BUSY", "Server is busy, try again.")
	errInternal         = errs.Internal("INTERNAL", "Request could not be processed.")
)

type clientHub interface {
	queueUnregister(c *client)
}

type clientHandlers interface {
	get(msgType string) (messageHandler, bool)
}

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

type inboundFrame struct {
	handler messageHandler
	msg     Message
}

type errorPayload struct {
	ForType string    `json:"for,omitempty"`
	Error   errorBody `json:"error"`
}

type errorBody struct {
	Status  string        `json:"status"`
	Message string        `json:"message"`
	Details []errs.Detail `json:"details,omitempty"`
}

func newClient(ctx context.Context, userID, sessionID uuid.UUID, hub clientHub, handlers clientHandlers, errFormatter errs.Formatter, conn *websocket.Conn) *client {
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

func (c *client) enqueue(msg []byte) bool {
	if c.closing.Load() {
		return false
	}

	select {
	case c.outbound <- msg:
		return true
	default:
		if c.closing.CompareAndSwap(false, true) {
			c.log.WarnContext(c.ctx, "closing slow websocket consumer")
			go c.closeWith(websocket.CloseTryAgainLater, "slow consumer")
		}
		return false
	}
}

// readPump reads frames, keeps the read deadline fresh, enforces limits, and
// hands validated frames to handlerWorker.
func (c *client) readPump() {
	c.conn.SetReadLimit(maxMessageSize)
	if err := c.conn.SetReadDeadline(time.Now().Add(pongWait)); err != nil {
		c.logIOError("failed to set initial read deadline", err)
		return
	}

	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(pongWait))
	})

	for {
		frameType, raw, err := c.conn.ReadMessage()
		if err != nil {
			c.logReadError(err)
			return
		}

		if err := c.conn.SetReadDeadline(time.Now().Add(pongWait)); err != nil {
			c.logIOError("failed to refresh read deadline", err)
			return
		}

		if frameType != websocket.TextMessage {
			c.closeWith(websocket.CloseUnsupportedData, "text frames only")
			return
		}

		if !c.limiter.Allow() {
			c.closeWith(websocket.ClosePolicyViolation, "rate limit exceeded")
			return
		}

		if !c.dispatch(raw) {
			return
		}
	}
}

func (c *client) dispatch(raw []byte) bool {
	var msg Message
	if err := json.Unmarshal(raw, &msg); err != nil {
		return c.strike(Message{}, errInvalidFrame)
	}

	if len(msg.RequestID) > maxRequestIDLength {
		return c.strike(Message{}, errInvalidRequestID)
	}

	if len(msg.Type) > maxTypeLength {
		return c.strike(Message{RequestID: msg.RequestID}, errUnknownType)
	}

	if msg.Type == "" {
		return c.strike(msg, errMissingType)
	}

	handler, ok := c.handlers.get(msg.Type)
	if !ok {
		return c.strike(msg, errUnknownType)
	}

	select {
	case c.inbound <- inboundFrame{handler: handler, msg: msg}:
	default:
		c.sendError(msg, errBusy)
	}
	return true
}

func (c *client) strike(req Message, err error) bool {
	c.strikes++

	c.log.DebugContext(c.ctx, "invalid websocket frame",
		"type", req.Type,
		"strikes", c.strikes,
		"error", err,
	)

	if c.strikes >= maxProtocolStrikes {
		c.closeWith(websocket.ClosePolicyViolation, "too many invalid frames")
		return false
	}

	c.sendError(req, err)
	return true
}

// writePump writes data and ping frames.
func (c *client) writePump() {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-c.ctx.Done():
			return

		case msg := <-c.outbound:
			if err := c.write(websocket.TextMessage, msg); err != nil {
				return
			}

		case <-ticker.C:
			if err := c.write(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func (c *client) write(frameType int, data []byte) error {
	if err := c.conn.SetWriteDeadline(time.Now().Add(writeWait)); err != nil {
		c.logIOError("failed to set websocket write deadline", err)
		return err
	}

	if err := c.conn.WriteMessage(frameType, data); err != nil {
		c.logIOError("failed to write websocket frame", err, "frame_type", frameType)
		return err
	}

	return nil
}

// markReady announces that the client is routable and starts handling its frames.
// It must be called at most once.
func (c *client) markReady() {
	c.registered.Store(true)

	frame, err := encodeMessage(msgReady, "", struct{}{})
	if err != nil {
		c.log.ErrorContext(c.ctx, "failed to encode ready frame", "error", err)
		go c.closeWith(websocket.CloseInternalServerErr, "internal error")
		return
	}
	c.enqueue(frame) // queued before any handler reply
	close(c.ready)
}

func (c *client) handlerWorker() {
	select {
	case <-c.ctx.Done():
		return
	case <-c.ready:
	}

	for {
		select {
		case <-c.ctx.Done():
			return
		case frame := <-c.inbound:
			if c.ctx.Err() != nil {
				return
			}
			c.executeHandler(frame)
		}
	}
}
func (c *client) executeHandler(frame inboundFrame) {
	msgType := frame.msg.Type

	defer func() {
		if r := recover(); r != nil {
			c.log.ErrorContext(c.ctx, "recovered panic in websocket handler",
				"type", msgType,
				"panic", r,
				"stack", string(debug.Stack()),
			)
			c.sendError(frame.msg, errInternal)
		}
	}()

	execCtx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), handlerTimeout)
	defer cancel()

	err := frame.handler(execCtx, Sender{
		UserID:    c.userID,
		SessionID: c.sessionID,
		RequestID: frame.msg.RequestID,
		reply:     c.enqueue,
	}, frame.msg.Data)
	if err == nil {
		return
	}

	appErr := errs.From(err)

	level := slog.LevelDebug
	switch appErr.Code() {
	case errs.CodeInternal, errs.CodeUnknown, errs.CodeDataLoss,
		errs.CodeDeadlineExceeded, errs.CodeUnavailable:
		level = slog.LevelError
	}

	c.log.Log(execCtx, level, "websocket handler failed",
		"type", msgType,
		"error", appErr,
	)

	c.sendError(frame.msg, appErr)
}

func (c *client) sendError(req Message, err error) {
	s := c.errFormatter.Format(errs.From(err), "")
	frame, err := encodeMessage(msgError, req.RequestID, errorPayload{
		ForType: req.Type,
		Error:   errorBody{Status: s.Code.String(), Message: s.Message, Details: s.Details},
	})
	if err != nil {
		c.log.ErrorContext(c.ctx, "failed to encode error frame", "error", err)
		return
	}
	c.enqueue(frame)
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
