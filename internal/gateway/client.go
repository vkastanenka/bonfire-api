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
	// Time allowed to write a message to the peer.
	writeWait = 10 * time.Second

	// Time allowed to read the next frame from the peer.
	pongWait = 60 * time.Second

	// Send pings to the peer with this interval. Must be less than pongWait.
	pingInterval = pongWait / 2

	// Maximum message size allowed from peer in bytes.
	maxMessageSize = 4096

	// Maximum size allowed for message request ids.
	maxRequestIDLength = 64

	// Maximum size allowed for message types.
	maxTypeLength = 128

	// Capacity of the client outbound queue. A full queue marks the
	// client as a slow consumer and closes it.
	sendBufferLength = 256

	// Inbound token bucket: sustained rate and burst, per connection.
	inboundRate  rate.Limit = 10
	inboundBurst            = 30

	// Capacity of the inbound queue which absorbs one full burst.
	inboundBufferLength = inboundBurst

	// Timeout for a single message handler.
	handlerTimeout = 5 * time.Second

	// How long closeWith waits to deliver the close frame before tearing the
	// connection down.
	closeWriteWait = time.Second

	// Number of invalid frames at which the connection is closed.
	maxProtocolStrikes = 10

	// A close frame's payload is at most 125 bytes, 2 of which hold the code.
	maxCloseReasonLength = 123

	// Frame type used to report problems back to a peer.
	messageTypeError = "ERROR"
)

var (
	// errInvalidRequestID means an inbound frame's request ID exceeds maxRequestIDLength.
	errInvalidRequestID = errs.InvalidArgument("INVALID_REQUEST_ID", "Request ID is too long.")

	// errInvalidFrame means an inbound frame cannot be decoded as valid JSON.
	errInvalidFrame = errs.InvalidArgument("INVALID_FRAME", "Frame is not valid JSON.")

	// errMissingType means an inbound frame has no message type.
	errMissingType = errs.InvalidArgument("MISSING_TYPE", "Frame is missing its type.")

	// errUnknownType means an inbound frame's type has no registered handler on the hub.
	errUnknownType = errs.InvalidArgument("UNKNOWN_TYPE", "Unknown frame type.")

	// errBusy means a client's inbound queue is full.
	errBusy = errs.Unavailable("SERVER_BUSY", "Server is busy, try again.")

	// errInternal means a handler panics or fails unexpectedly.
	errInternal = errs.Internal("INTERNAL", "Request could not be processed.")
)

// client represents a single active, bidirectional WebSocket connection.
type client struct {
	id        uuid.UUID
	userID    uuid.UUID
	sessionID uuid.UUID

	hub     *Hub              // Hub instance that the client belongs to.
	conn    *websocket.Conn   // WebSocket connection.
	send    chan []byte       // Buffers outbound frames for writes.
	inbound chan inboundFrame // Buffers inbound frames for handler execution.
	limiter *rate.Limiter     // Enforces inbound frame rate and burst.

	ctx        context.Context
	ctxCancel  context.CancelFunc
	started    atomic.Bool    // Set by startPumps; makes repeat calls no-ops.
	registered atomic.Bool    // Set once registration succeeds; gates heartbeats.
	closeOnce  sync.Once      // Runs closeWith's teardown once.
	closing    atomic.Bool    // Set when close begins; enqueue then drops frames.
	wg         sync.WaitGroup // Tracks all goroutines launched by startPumps.

	done    chan struct{} // Closed when all goroutines have finished exiting.
	strikes int           // Counts invalid frames; accessed only by readPump.

	log *slog.Logger // Tags every record with the connection's IDs.
}

// inboundFrame is a validated inbound message with its resolved handler.
type inboundFrame struct {
	handler MessageHandler
	msg     Message
}

// errorPayload is the data of an ERROR frame.
type errorPayload struct {
	ForType string    `json:"for,omitempty"`
	Error   errorBody `json:"error"`
}

// errorBody is an AIP-193 formatted error.
type errorBody struct {
	Status  string        `json:"status"`
	Message string        `json:"message"`
	Details []errs.Detail `json:"details,omitempty"`
}

// newClient returns a ws client whose context is derived from ctx.
func newClient(ctx context.Context, userID, sessionID uuid.UUID, hub *Hub, conn *websocket.Conn) *client {
	clientCtx, cancel := context.WithCancel(ctx)
	id := uuid.New()

	return &client{
		id:        id,
		userID:    userID,
		sessionID: sessionID,
		hub:       hub,
		conn:      conn,
		send:      make(chan []byte, sendBufferLength),
		inbound:   make(chan inboundFrame, inboundBufferLength),
		limiter:   rate.NewLimiter(inboundRate, inboundBurst),
		ctx:       clientCtx,
		ctxCancel: cancel,
		done:      make(chan struct{}),
		log: slog.With(
			"client_id", id,
			"user_id", userID,
			"session_id", sessionID,
		),
	}
}

// startPumps launches the background goroutines for the connection. It is a
// no-op if called more than once.
func (c *client) startPumps() {
	if !c.started.CompareAndSwap(false, true) {
		return
	}

	c.wg.Add(3)
	c.goSafe("write pump", c.writePump, c.close)
	c.goSafe("read pump", c.readPump, func() {
		c.close()
		c.hub.UnregisterClient(c)
	})
	c.goSafe("handler worker", c.handlerWorker, nil)

	go func() {
		c.wg.Wait()
		close(c.done)
	}()
}

// wait blocks until every goroutine started by startPumps has exited or ctx
// is done. It returns immediately if the pumps were never started.
func (c *client) wait(ctx context.Context) {
	if !c.started.Load() {
		return
	}

	select {
	case <-c.done:
	case <-ctx.Done():
	}
}

// close closes the connection with a normal closure.
func (c *client) close() {
	c.closeWith(websocket.CloseNormalClosure, "")
}

// closeWith cancels the client context, makes an attempt to deliver
// a close frame with the given code and reason, and closes the connection.
func (c *client) closeWith(code int, reason string) {
	c.closeOnce.Do(func() {
		c.closing.Store(true)
		c.ctxCancel()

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

// enqueue queues a frame without blocking. It returns false if the frame was
// dropped. A full queue closes the client with 1013 (try again later).
func (c *client) enqueue(msg []byte) bool {
	if c.closing.Load() {
		return false
	}

	select {
	case c.send <- msg:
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

		// Any inbound frame proves the peer is alive, not just pongs.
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

// dispatch validates a raw frame and queues it for the handler worker. A frame
// that doesn't fit in the queue is rejected with errBusy. It returns false if
// the connection was closed and readPump should stop.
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

	handler, ok := c.hub.GetHandler(msg.Type)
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

// strike records a protocol violation, tells the client, and closes the
// connection after maxProtocolStrikes. It returns false if the connection was closed.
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

// writePump is the only goroutine that writes data and ping frames.
func (c *client) writePump() {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-c.ctx.Done():
			return

		case msg := <-c.send:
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

// write sends one frame under a fresh write deadline.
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

// handlerWorker runs inbound handlers one at a time, so frames from a single
// connection are processed in the order they arrived. Frames still queued when
// the client closes are dropped.
func (c *client) handlerWorker() {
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

// executeHandler runs one handler with a timeout and panic protection, and
// reports failures back to the client.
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

	// Detached from c.ctx so a disconnect doesn't abort a write halfway.
	execCtx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), handlerTimeout)
	defer cancel()

	err := frame.handler(execCtx, c, frame.msg)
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

// sendError reports err to the client.
func (c *client) sendError(req Message, err error) {
	s := c.hub.errFormatter.Format(errs.From(err), "")
	frame, err := encodeMessage(messageTypeError, req.RequestID, errorPayload{
		ForType: req.Type,
		Error:   errorBody{Status: s.Code.String(), Message: s.Message, Details: s.Details},
	})
	if err != nil {
		c.log.ErrorContext(c.ctx, "failed to encode error frame", "error", err)
		return
	}
	c.enqueue(frame)
}

// logIOError logs a network error at Warn, or Debug if we are already closing
// (where errors on the dead connection are expected noise).
func (c *client) logIOError(msg string, err error, attrs ...any) {
	level := slog.LevelWarn
	if c.ctx.Err() != nil {
		level = slog.LevelDebug
	}
	c.log.Log(c.ctx, level, msg, append(attrs, "error", err)...)
}

// logReadError logs why the read loop ended. Normal closes and our own
// shutdown are Debug; genuinely unexpected close codes are Warn.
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

// goSafe runs fn on a tracked goroutine. A panic is logged and closes the
// connection with 1011. cleanup, if non-nil, runs after fn returns or panics.
func (c *client) goSafe(name string, fn, cleanup func()) {
	go func() {
		defer c.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				c.log.ErrorContext(c.ctx, "recovered panic in websocket goroutine",
					"goroutine", name,
					"panic", r,
					"stack", string(debug.Stack()),
				)
				c.closeWith(websocket.CloseInternalServerErr, "internal error")
			}
			if cleanup != nil {
				cleanup()
			}
		}()

		fn()
	}()
}
