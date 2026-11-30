package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

// Network and buffer configuration governing connection lifecycles.
const (
	// Time allowed to write a message to the peer.
	writeWait = 10 * time.Second

	// Time allowed to read the next pong message from the peer.
	pongWait = 30 * time.Second

	// Send pings to peer with this period. Must be less than pongWait.
	pingPeriod = 20 * time.Second

	// Maximum message size allowed from peer in bytes (4 KB).
	maxMessageSize = 4096

	// Channel buffer capacity for outgoing messages per client.
	sendBufferLength = 256

	// Timeout for processing individual incoming message handlers.
	handlerTimeout = 5 * time.Second
)

// Client represents a single active, bidirectional WebSocket connection.
type Client struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	SessionID uuid.UUID
	Hub       *Hub
	Conn      *websocket.Conn
	Send      chan []byte

	ctx       context.Context
	ctxCancel context.CancelFunc
	closeOnce sync.Once
	wg        sync.WaitGroup
}

func (c *Client) GetUserID() uuid.UUID    { return c.UserID }
func (c *Client) GetSessionID() uuid.UUID { return c.SessionID }

// NewClient initializes a Client instance with its own isolated cancellation context.
func NewClient(ctx context.Context, userID, sessionID uuid.UUID, hub *Hub, conn *websocket.Conn) *Client {
	clientCtx, cancel := context.WithCancel(ctx)
	return &Client{
		ID:        uuid.New(),
		UserID:    userID,
		SessionID: sessionID,
		Hub:       hub,
		Conn:      conn,
		Send:      make(chan []byte, sendBufferLength),
		ctx:       clientCtx,
		ctxCancel: cancel,
	}
}

// Close gracefully cancels the client context and terminates the network connection.
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		c.ctxCancel()
		if err := c.Conn.Close(); err != nil {
			slog.DebugContext(c.ctx, "failed to close websocket connection cleanly",
				"user_id", c.UserID,
				"session_id", c.SessionID,
				"error", err,
			)
		}
	})
}

// StartPumps launches the background read and write loops for the client connection.
func (c *Client) StartPumps() {
	c.wg.Add(2)

	go func() {
		defer c.wg.Done()
		c.writePump()
	}()

	go func() {
		defer c.wg.Done()
		c.readPump()
	}()
}

// writePump handles outbound network operations and heartbeats.
func (c *Client) writePump() {
	ticker := time.NewTicker(pingPeriod)
	defer func() {
		ticker.Stop()
		c.Close()
	}()

	for {
		select {
		case <-c.ctx.Done():
			c.sendCloseFrame()
			return

		case message, ok := <-c.Send:
			if !ok {
				c.sendCloseFrame()
				return
			}
			if err := c.drainOutboundMessages(message); err != nil {
				return
			}

		case <-ticker.C:
			if err := c.writePing(); err != nil {
				return
			}
		}
	}
}

// sendCloseFrame attempts to write a standard WebSocket close control frame before teardown.
func (c *Client) sendCloseFrame() {
	if err := c.Conn.SetWriteDeadline(time.Now().Add(writeWait)); err != nil {
		slog.DebugContext(c.ctx, "failed to set write deadline for close frame",
			"user_id", c.UserID,
			"session_id", c.SessionID,
			"error", err,
		)
		return
	}

	if err := c.Conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "")); err != nil {
		slog.DebugContext(c.ctx, "failed to write websocket close frame",
			"user_id", c.UserID,
			"session_id", c.SessionID,
			"error", err,
		)
	}
}

// drainOutboundMessages writes the initial message and any immediately queued messages as separate text frames.
func (c *Client) drainOutboundMessages(firstMsg []byte) error {
	if err := c.writeTextFrame(firstMsg); err != nil {
		return err
	}

	for {
		select {
		case msg, ok := <-c.Send:
			if !ok {
				return fmt.Errorf("send channel closed during outbound drain")
			}
			if err := c.writeTextFrame(msg); err != nil {
				return err
			}
		default:
			return nil
		}
	}
}

// writeTextFrame sends a single JSON message as its own WebSocket text frame.
func (c *Client) writeTextFrame(msg []byte) error {
	if err := c.Conn.SetWriteDeadline(time.Now().Add(writeWait)); err != nil {
		slog.ErrorContext(c.ctx, "failed to set write deadline for text frame",
			"user_id", c.UserID,
			"session_id", c.SessionID,
			"error", err,
		)
		return err
	}

	if err := c.Conn.WriteMessage(websocket.TextMessage, msg); err != nil {
		slog.ErrorContext(c.ctx, "failed to write websocket text frame",
			"user_id", c.UserID,
			"session_id", c.SessionID,
			"error", err,
		)
		return err
	}

	return nil
}

// writePing issues a WebSocket Control Ping frame with a write deadline.
func (c *Client) writePing() error {
	if err := c.Conn.SetWriteDeadline(time.Now().Add(writeWait)); err != nil {
		slog.ErrorContext(c.ctx, "failed to set write deadline for ping",
			"user_id", c.UserID,
			"session_id", c.SessionID,
			"error", err,
		)
		return err
	}

	if err := c.Conn.WriteMessage(websocket.PingMessage, nil); err != nil {
		slog.ErrorContext(c.ctx, "failed to write ping message",
			"user_id", c.UserID,
			"session_id", c.SessionID,
			"error", err,
		)
		return err
	}

	return nil
}

// readPump receives incoming frames, refreshes read deadlines, and dispatches handlers.
func (c *Client) readPump() {
	defer func() {
		c.Hub.unregister <- c
		c.Close()
	}()

	c.Conn.SetReadLimit(maxMessageSize)
	if err := c.Conn.SetReadDeadline(time.Now().Add(pongWait)); err != nil {
		slog.ErrorContext(c.ctx, "failed to set initial read deadline",
			"user_id", c.UserID,
			"session_id", c.SessionID,
			"error", err,
		)
		return
	}

	c.Conn.SetPongHandler(func(string) error {
		if err := c.Conn.SetReadDeadline(time.Now().Add(pongWait)); err != nil {
			slog.ErrorContext(c.ctx, "failed to refresh read deadline on pong",
				"user_id", c.UserID,
				"session_id", c.SessionID,
				"error", err,
			)
			return err
		}

		go func() {
			hbCtx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), 3*time.Second)
			defer cancel()

			if err := c.Hub.service.Heartbeat(hbCtx, c.UserID); err != nil {
				slog.ErrorContext(c.ctx, "failed to extend user cache ttl on heartbeat",
					"user_id", c.UserID,
					"error", err,
				)
			}
		}()

		return nil
	})

	for {
		_, msg, err := c.Conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
				slog.ErrorContext(c.ctx, "websocket read error",
					"user_id", c.UserID,
					"session_id", c.SessionID,
					"error", err,
				)
			}
			break
		}

		c.handleMessage(msg)
	}
}

// handleMessage parses inbound message envelopes and dispatches registered event handlers.
func (c *Client) handleMessage(rawMsg []byte) {
	var msg Message
	if err := json.Unmarshal(rawMsg, &msg); err != nil {
		slog.WarnContext(c.ctx, "failed to unmarshal websocket message",
			"error", err,
			"user_id", c.UserID,
			"session_id", c.SessionID,
		)
		return
	}

	if msg.Type == "" {
		slog.WarnContext(c.ctx, "websocket message missing type field",
			"user_id", c.UserID,
			"session_id", c.SessionID,
		)
		return
	}

	handler, exists := c.Hub.GetHandler(msg.Type)
	if !exists {
		slog.WarnContext(c.ctx, "unregistered websocket event type",
			"type", msg.Type,
			"user_id", c.UserID,
			"session_id", c.SessionID,
		)
		return
	}

	go c.executeHandler(handler, msg)
}

// executeHandler executes an event handler with timeout context controls and panic safety guarantees.
func (c *Client) executeHandler(h MessageHandler, msg Message) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(c.ctx, "recovered panic in websocket handler",
				"type", msg.Type,
				"user_id", c.UserID,
				"session_id", c.SessionID,
				"panic", r,
			)
		}
	}()

	execCtx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), handlerTimeout)
	defer cancel()

	if err := h(execCtx, c, msg.Data); err != nil {
		slog.ErrorContext(execCtx, "websocket handler execution failed",
			"type", msg.Type,
			"user_id", c.UserID,
			"session_id", c.SessionID,
			"error", err,
		)
	}
}
