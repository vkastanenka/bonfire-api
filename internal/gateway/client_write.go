package gateway

import (
	"time"

	"bonfire-api/internal/errs"

	"github.com/gorilla/websocket"
)

const (
	writeWait            = 10 * time.Second
	pingInterval         = pongWait / 2
	outboundBufferLength = 256
)

type (
	errorPayload struct {
		ForType string    `json:"for,omitempty"`
		Error   errorBody `json:"error"`
	}

	errorBody struct {
		Status  string        `json:"status"`
		Message string        `json:"message"`
		Details []errs.Detail `json:"details,omitempty"`
	}
)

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
