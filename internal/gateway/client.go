package gateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"golang.org/x/time/rate"

	"bonfire-api/internal/errs"
)

// Network, buffer, and abuse-protection configuration for a client connection.
const (
	// Time allowed to write a message to the peer.
	writeWait = 10 * time.Second

	// Time allowed to read the next frame (any frame, or a pong) from the peer.
	pongWait = 60 * time.Second

	// Send pings to the peer with this period. Must be less than pongWait.
	pingPeriod = pongWait * 9 / 10

	// Maximum message size allowed from peer in bytes (4 KB).
	maxMessageSize = 4096

	// Maximum size allowed for message request ids.
	maxRequestIDLength = 64

	// Capacity of the per-client outbound queue. A full queue marks the
	// client as a slow consumer and closes it.
	sendBufferLength = 256

	// Maximum frames written per writePump iteration, so pings and
	// cancellation are never starved by a busy outbound queue. Capped to at
	// most a quarter of sendBufferLength so a full queue still yields
	// periodically.
	maxWriteBatch = sendBufferLength / 4

	// Inbound token bucket: sustained rate and burst, per connection.
	inboundRate  rate.Limit = 10
	inboundBurst            = 30

	// Capacity of the per-client inbound queue feeding the handler worker.
	// Must be at least inboundBurst so a permitted burst does not overflow
	// the queue before handlerWorker drains it.
	inboundBufferLength = inboundBurst + 2

	// Timeout for a single inbound message handler.
	handlerTimeout = 5 * time.Second

	// How long CloseWith waits to deliver the close frame before tearing the
	// connection down regardless.
	closeWriteWait = time.Second

	// Redis registration is refreshed this often. A quarter of the TTL leaves room
	// for two consecutive failures before the key expires.
	heartbeatPeriod = UserCacheTTL / 4

	// Per-attempt timeout for a heartbeat call. Capped to at most half of
	// heartbeatPeriod so a slow refresh cannot overlap with the next tick.
	heartbeatTimeout = min(3*time.Second, heartbeatPeriod/2)

	// Malformed or unknown frames tolerated before the connection is closed.
	maxProtocolStrikes = 10
)

// MessageTypeError is the frame type used to report problems back to a client.
const MessageTypeError = "ERROR"

// Sentinel gateway errors returned or sent in ERROR frames for wire, routing,
// and handler failures.
var (
	// ErrInvalidRequestID is returned when an inbound frame's request ID
	// exceeds maxRequestIDLength.
	ErrInvalidRequestID = errs.InvalidArgument("INVALID_REQUEST_ID", "Request ID is too long.")

	// ErrInvalidFrame is returned when an inbound frame cannot be decoded as
	// valid JSON.
	ErrInvalidFrame = errs.InvalidArgument("INVALID_FRAME", "Frame is not valid JSON.")

	// ErrMissingType is returned when an inbound frame omits its message type.
	ErrMissingType = errs.InvalidArgument("MISSING_TYPE", "Frame is missing its type.")

	// ErrUnknownType is returned when an inbound frame's type has no
	// registered handler on the hub.
	ErrUnknownType = errs.InvalidArgument("UNKNOWN_TYPE", "Unknown frame type.")

	// ErrInvalidPayload is returned when an inbound frame's payload fails
	// validation or unmarshaling.
	ErrInvalidPayload = errs.InvalidArgument("INVALID_PAYLOAD", "Payload is malformed.")

	// ErrInternal is returned when a handler panics or fails unexpectedly.
	ErrInternal = errs.Internal("INTERNAL", "Request could not be processed.")

	// ErrBusy is returned when a client's inbound queue is full.
	ErrBusy = errs.Unavailable("SERVER_BUSY", "Server is busy, try again.")
)

// Client represents a single active, bidirectional WebSocket connection.
//
// Goroutines (started by StartPumps, all tracked by wg):
//   - writePump: the only goroutine that writes data/ping frames
//   - readPump: reads, validates, rate limits and enqueues inbound frames
//   - handlerWorker: runs handlers one at a time, preserving frame order
//   - heartbeatLoop: refreshes the shared cache registration
//
// The outbound queue (send) is never closed. Producers use Enqueue.
type Client struct {
	ID        uuid.UUID // Uniquely identifies this connection instance. (TODO: Necessary? Doesn't userID + sessionID already identify?)
	UserID    uuid.UUID // Identifies the authenticated user owning the connection.
	SessionID uuid.UUID // Identifies the user session associated with the connection.

	hub     *Hub              // Manages active clients, message handlers, error formatting, and cache heartbeats.
	conn    *websocket.Conn   // Underlying WebSocket connection.
	send    chan []byte       // Buffers serialized outbound frames for writePump; never closed (producers use Enqueue).
	inbound chan inboundFrame // Buffers validated frames for sequential execution in handlerWorker.
	limiter *rate.Limiter     // Enforces the per-connection inbound frame rate and burst.

	ctx       context.Context    // Governs client-scoped cancellation and teardown.
	ctxCancel context.CancelFunc // Cancels client-scoped operations on shutdown.
	closeOnce sync.Once          // Ensures CloseWith runs its teardown sequence at most once.
	closing   atomic.Bool        // Marks shutdown in progress so producers fail fast and slow-consumer closes run once.
	started   atomic.Bool        // Ensures StartPumps launches client goroutines at most once.
	wg        sync.WaitGroup     // Tracks all goroutines launched by StartPumps.

	done          chan struct{} // Closed when all tracked client goroutines have finished exiting.
	heartbeatDone chan struct{} // Closed when heartbeatLoop exits so hub unregistration cannot race a late heartbeat.

	strikes int // Counts malformed or invalid frames; accessed only by readPump.
}

// inboundFrame is a validated inbound message with its resolved handler.
type inboundFrame struct {
	handler MessageHandler
	msg     Message
}

// ErrorPayload is the data of an ERROR frame.
type ErrorPayload struct {
	ForType   string    `json:"for,omitempty"`
	RequestID string    `json:"id,omitempty"`
	Error     ErrorBody `json:"error"`
}

type ErrorBody struct {
	Status  string        `json:"status"`
	Message string        `json:"message"`
	Details []errs.Detail `json:"details,omitempty"`
}

// ---------------------------------------------------------------------------
// Constructor & exported lifecycle
// ---------------------------------------------------------------------------

// newClient initializes a Client with its own cancellation context. ctx should
// be tied to the lifetime of the gateway.
func newClient(ctx context.Context, userID, sessionID uuid.UUID, hub *Hub, conn *websocket.Conn) *Client {
	clientCtx, cancel := context.WithCancel(ctx)
	return &Client{
		ID:            uuid.New(),
		UserID:        userID,
		SessionID:     sessionID,
		hub:           hub,
		conn:          conn,
		send:          make(chan []byte, sendBufferLength),
		inbound:       make(chan inboundFrame, inboundBufferLength),
		limiter:       rate.NewLimiter(inboundRate, inboundBurst),
		ctx:           clientCtx,
		ctxCancel:     cancel,
		done:          make(chan struct{}),
		heartbeatDone: make(chan struct{}),
	}
}

// Enqueue queues a frame for delivery without blocking. It returns false if
// the frame was dropped. A full queue means the peer cannot keep up, so the
// client is closed with 1013 (try again later).
func (c *Client) Enqueue(msg []byte) bool {
	if c.closing.Load() {
		return false
	}

	select {
	case c.send <- msg:
		return true
	default:
		// CloseWith can block briefly writing the close frame, and callers
		// (the hub) may hold locks, so close asynchronously. The CAS ensures
		// only one closer is spawned.
		if c.closing.CompareAndSwap(false, true) {
			slog.WarnContext(c.ctx, "closing slow websocket consumer",
				"client_id", c.ID,
				"user_id", c.UserID,
				"session_id", c.SessionID,
			)
			go c.CloseWith(websocket.CloseTryAgainLater, "slow consumer")
		}
		return false
	}
}

// Close closes the connection with a normal closure.
func (c *Client) Close() {
	c.CloseWith(websocket.CloseNormalClosure, "")
}

// CloseWith cancels the client context, makes an attempt to deliver
// a close frame with the given code and reason, and closes the connection.
func (c *Client) CloseWith(code int, reason string) {
	c.closeOnce.Do(func() {
		c.closing.Store(true)
		c.ctxCancel()

		if len(reason) > 123 {
			reason = reason[:123]
		}

		frame := websocket.FormatCloseMessage(code, reason)
		if err := c.conn.WriteControl(websocket.CloseMessage, frame, time.Now().Add(closeWriteWait)); err != nil {
			slog.DebugContext(c.ctx, "failed to write websocket close frame",
				"client_id", c.ID,
				"user_id", c.UserID,
				"session_id", c.SessionID,
				"error", err,
			)
		}

		if err := c.conn.Close(); err != nil {
			slog.DebugContext(c.ctx, "failed to close websocket connection cleanly",
				"client_id", c.ID,
				"user_id", c.UserID,
				"session_id", c.SessionID,
				"error", err,
			)
		}
	})
}

// StartPumps launches the background goroutines for the connection. It is a
// no-op if called more than once.
func (c *Client) StartPumps() {
	if !c.started.CompareAndSwap(false, true) {
		return
	}

	c.wg.Add(4)
	c.goSafe("write pump", c.writePump, c.Close)
	c.goSafe("read pump", c.readPump, func() {
		c.Close()
		c.hub.UnregisterClient(c)
	})
	c.goSafe("handler worker", c.handlerWorker, nil)
	c.goSafe("heartbeat loop", c.heartbeatLoop, nil)

	go func() {
		c.wg.Wait()
		close(c.done)
	}()
}

// Wait blocks until every goroutine started by StartPumps has exited or ctx
// is done. It returns immediately if the pumps were never started.
func (c *Client) Wait(ctx context.Context) {
	if !c.started.Load() {
		return
	}

	select {
	case <-c.done:
	case <-ctx.Done():
	}
}

// waitHeartbeatStopped blocks until the heartbeat loop has exited or ctx is
// done. It returns immediately if the pumps were never started.
func (c *Client) waitHeartbeatStopped(ctx context.Context) {
	if !c.started.Load() {
		return
	}

	select {
	case <-c.heartbeatDone:
	case <-ctx.Done():
	}
}

// goSafe runs fn on a tracked goroutine. A panic is logged and closes the
// connection with 1011. cleanup, if non-nil, runs after fn returns or panics.
func (c *Client) goSafe(name string, fn, cleanup func()) {
	go func() {
		defer c.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(c.ctx, "recovered panic in websocket goroutine",
					"goroutine", name,
					"client_id", c.ID,
					"user_id", c.UserID,
					"session_id", c.SessionID,
					"panic", r,
					"stack", string(debug.Stack()),
				)
				c.CloseWith(websocket.CloseInternalServerErr, "internal error")
			}
			if cleanup != nil {
				cleanup()
			}
		}()

		fn()
	}()
}

// ---------------------------------------------------------------------------
// Write
// ---------------------------------------------------------------------------

// writePump is the only goroutine that writes data and ping frames. Close
// frames go through CloseWith.
func (c *Client) writePump() {
	ticker := time.NewTicker(pingPeriod)
	defer ticker.Stop()

	for {
		select {
		case <-c.ctx.Done():
			return

		case msg := <-c.send:
			if err := c.writeBatch(msg); err != nil {
				return
			}

		case <-ticker.C:
			if err := c.write(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

// writeBatch writes first and then up to maxWriteBatch-1 immediately queued
// messages, each as its own text frame. The cap returns control to writePump so
// a saturated queue cannot starve pings (which would trip the peer's read
// deadline) or cancellation.
func (c *Client) writeBatch(first []byte) error {
	if err := c.write(websocket.TextMessage, first); err != nil {
		return err
	}

	for i := 1; i < maxWriteBatch; i++ {
		select {
		case msg := <-c.send:
			if err := c.write(websocket.TextMessage, msg); err != nil {
				return err
			}
		default:
			return nil
		}
	}

	return nil
}

// write sends one frame under a fresh write deadline.
func (c *Client) write(frameType int, data []byte) error {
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

// ---------------------------------------------------------------------------
// Read
// ---------------------------------------------------------------------------

// readPump reads frames, keeps the read deadline fresh, enforces limits, and
// hands validated frames to handlerWorker.
func (c *Client) readPump() {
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
			c.CloseWith(websocket.CloseUnsupportedData, "text frames only")
			return
		}

		if !c.limiter.Allow() {
			c.CloseWith(websocket.ClosePolicyViolation, "rate limit exceeded")
			return
		}

		if !c.dispatch(raw) {
			return
		}
	}
}

// dispatch validates a raw frame and queues it for the handler worker. A frame
// that doesn't fit in the queue is rejected with ErrBusy. It returns false if
// the connection was closed and readPump should stop.
func (c *Client) dispatch(raw []byte) bool {
	var msg Message
	if err := json.Unmarshal(raw, &msg); err != nil {
		return c.strike(Message{}, ErrInvalidFrame)
	}

	if len(msg.RequestID) > maxRequestIDLength {
		return c.strike(Message{Type: msg.Type}, ErrInvalidRequestID)
	}

	if msg.Type == "" {
		return c.strike(msg, ErrMissingType)
	}

	handler, ok := c.hub.GetHandler(msg.Type)
	if !ok {
		return c.strike(msg, ErrUnknownType)
	}

	select {
	case c.inbound <- inboundFrame{handler: handler, msg: msg}:
	default:
		c.sendError(msg, ErrBusy)
	}
	return true
}

// strike records a protocol violation, tells the client, and closes the
// connection after maxProtocolStrikes. It logs at Debug so a misbehaving client
// cannot flood the logs. It returns false if the connection was closed.
func (c *Client) strike(req Message, err error) bool {
	c.strikes++

	slog.DebugContext(c.ctx, "invalid websocket frame",
		"client_id", c.ID,
		"user_id", c.UserID,
		"session_id", c.SessionID,
		"type", req.Type,
		"strikes", c.strikes,
		"error", err,
	)

	if c.strikes >= maxProtocolStrikes {
		c.CloseWith(websocket.ClosePolicyViolation, "too many invalid frames")
		return false
	}

	c.sendError(req, err)
	return true
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

// handlerWorker runs inbound handlers one at a time, so frames from a single
// connection are processed in the order they arrived. Frames still queued when
// the client closes are dropped: they were never acknowledged, so clients must
// not assume delivery of frames sent just before a disconnect.
func (c *Client) handlerWorker() {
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
//
// The handler context is deliberately detached from the client's cancellation:
// a user who sends a message and immediately closes the tab should not have the
// write aborted halfway. The timeout still bounds it.
func (c *Client) executeHandler(frame inboundFrame) {
	msgType := frame.msg.Type

	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(c.ctx, "recovered panic in websocket handler",
				"type", msgType,
				"client_id", c.ID,
				"user_id", c.UserID,
				"session_id", c.SessionID,
				"panic", r,
				"stack", string(debug.Stack()),
			)
			c.sendError(frame.msg, ErrInternal)
		}
	}()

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

	slog.Log(execCtx, level, "websocket handler failed",
		"type", msgType,
		"client_id", c.ID,
		"user_id", c.UserID,
		"session_id", c.SessionID,
		"error", appErr,
	)

	c.sendError(frame.msg, appErr)
}

// ---------------------------------------------------------------------------
// Heartbeat
// ---------------------------------------------------------------------------

// heartbeatLoop periodically re-asserts this connection's registration in the
// shared cache. The hub's heartbeat is idempotent, so it also repairs a
// registration lost to a cache failover or TTL lapse.
func (c *Client) heartbeatLoop() {
	defer close(c.heartbeatDone)

	ticker := time.NewTicker(heartbeatPeriod)
	defer ticker.Stop()

	for {
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
			c.heartbeat()
		}
	}
}

// heartbeat runs one refresh. It is detached from client cancellation so a
// call that has started always completes before heartbeatDone is closed and
// the hub unregisters the client.
func (c *Client) heartbeat() {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), heartbeatTimeout)
	defer cancel()

	if err := c.hub.heartbeat(ctx, c); err != nil {
		slog.WarnContext(ctx, "failed to refresh websocket registration",
			"client_id", c.ID,
			"user_id", c.UserID,
			"session_id", c.SessionID,
			"error", err,
		)
	}
}

// ---------------------------------------------------------------------------
// Error reporting & logging
// ---------------------------------------------------------------------------

// sendError reports err to the client. req is the frame that caused it.
func (c *Client) sendError(req Message, err error) {
	s := c.hub.errFormatter.Format(errs.From(err), "")
	data, mErr := json.Marshal(ErrorPayload{
		ForType:   req.Type,
		RequestID: req.RequestID,
		Error:     ErrorBody{Status: s.Code.String(), Message: s.Message, Details: s.Details},
	})
	if mErr != nil {
		return
	}
	frame, mErr := json.Marshal(Message{Type: MessageTypeError, Data: data})
	if mErr != nil {
		return
	}
	c.Enqueue(frame)
}

// logIOError logs a network error at Warn, or Debug if we are already closing
// (where errors on the dead connection are expected noise).
func (c *Client) logIOError(msg string, err error, attrs ...any) {
	level := slog.LevelWarn
	if c.ctx.Err() != nil {
		level = slog.LevelDebug
	}

	attrs = append([]any{
		"client_id", c.ID,
		"user_id", c.UserID,
		"session_id", c.SessionID,
		"error", err,
	}, attrs...)
	slog.Log(c.ctx, level, msg, attrs...)
}

// logReadError logs why the read loop ended. Normal closes and our own
// shutdown are Debug; genuinely unexpected close codes are Warn.
func (c *Client) logReadError(err error) {
	level := slog.LevelDebug
	if c.ctx.Err() == nil && websocket.IsUnexpectedCloseError(err,
		websocket.CloseNormalClosure,
		websocket.CloseGoingAway,
		websocket.CloseNoStatusReceived,
		websocket.CloseAbnormalClosure,
	) {
		level = slog.LevelWarn
	}

	slog.Log(c.ctx, level, "websocket read ended",
		"client_id", c.ID,
		"user_id", c.UserID,
		"session_id", c.SessionID,
		"error", err,
	)
}
