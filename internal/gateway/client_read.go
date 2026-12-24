package gateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"runtime/debug"
	"time"

	"bonfire-api/internal/errs"

	"github.com/gorilla/websocket"
	"golang.org/x/time/rate"
)

const (
	pongWait       = 60 * time.Second
	maxMessageSize = 4096

	maxRequestIDLength = 64
	maxTypeLength      = 128

	inboundRate         rate.Limit = 10
	inboundBurst                   = 30
	inboundBufferLength            = inboundBurst

	handlerTimeout     = 5 * time.Second
	maxProtocolStrikes = 10
)

var (
	errInvalidRequestID = errs.InvalidArgument("GATEWAY_INVALID_REQUEST_ID", "Request ID is too long.")
	errInvalidFrame     = errs.InvalidArgument("GATEWAY_INVALID_FRAME", "Frame is not valid JSON.")
	errMissingType      = errs.InvalidArgument("GATEWAY_MISSING_TYPE", "Frame is missing its type.")
	errUnknownType      = errs.InvalidArgument("GATEWAY_UNKNOWN_TYPE", "Unknown frame type.")
	errBusy             = errs.Unavailable("GATEWAY_SERVER_BUSY", "Server is busy, try again.")
	errInternal         = errs.Internal("GATEWAY_INTERNAL", "Request could not be processed.")
)

type inboundFrame struct {
	handler messageHandler
	msg     Message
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
