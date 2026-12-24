package gateway

import (
	"context"
	"encoding/json"
	"time"

	"bonfire-api/internal/redisx"
	"bonfire-api/internal/util"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

const (
	resubscribeBase = 500 * time.Millisecond
	resubscribeMax  = 10 * time.Second
)

// subscribeWorker keeps the hub subscribed to its events channel until ctx ends.
func (h *Hub) subscribeWorker(ctx context.Context) {
	attempt := 0

	for ctx.Err() == nil {
		err := h.subscribe(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			attempt++
			delay := util.Backoff(attempt, resubscribeBase, resubscribeMax)
			h.log.ErrorContext(ctx, "failed to subscribe to hub events",
				"attempt", attempt,
				"retry_in", delay.Round(time.Millisecond),
				"error", err,
			)
			if !util.SleepCtx(ctx, delay) {
				return
			}
			continue
		}

		attempt = 0

		if !util.SleepCtx(ctx, resubscribeBase) {
			return
		}
	}
}

func (h *Hub) subscribe(ctx context.Context) error {
	sub, err := h.pubsub.Subscribe(ctx, hubEventsChannel(h.id))
	if err != nil {
		return err
	}

	h.log.InfoContext(ctx, "subscribed to hub events")

	h.resyncAll()
	h.listen(ctx, sub)

	if err := sub.Close(); err != nil && ctx.Err() == nil {
		h.log.WarnContext(ctx, "failed to close subscription", "error", err)
	}

	return nil
}

func (h *Hub) listen(ctx context.Context, sub *redisx.Subscription) {
	ch := sub.Channel()

	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch:
			if !ok {
				if ctx.Err() == nil {
					h.log.WarnContext(ctx, "hub subscription closed")
				}
				return
			}
			if msg.Gap {
				h.resyncAll()
				continue
			}
			h.deliver(ctx, msg.Payload)
		}
	}
}

func (h *Hub) deliver(ctx context.Context, payload string) {
	defer func() {
		if r := recover(); r != nil {
			h.log.ErrorContext(ctx, "recovered panic delivering hub event", "panic", r)
		}
	}()

	var event hubEvent
	if err := json.Unmarshal([]byte(payload), &event); err != nil {
		h.log.ErrorContext(ctx, "failed to unmarshal hub event", "error", err)
		return
	}
	if event.Close == nil && len(event.Message) == 0 {
		return
	}

	targets := h.lookupClients(event.SessionIDs)
	for _, c := range targets {
		if event.Close != nil {
			code := sanitizeCloseCode(event.Close.Code)
			reason := event.Close.Reason
			go h.closeSession(ctx, c, code, reason)
			continue
		}
		c.enqueue(event.Message)
	}
}

func (h *Hub) lookupClients(sessionIDs []uuid.UUID) []*client {
	h.mu.RLock()
	defer h.mu.RUnlock()

	targets := make([]*client, 0, len(sessionIDs))
	for _, sessionID := range sessionIDs {
		if c, ok := h.clients[sessionID]; ok {
			targets = append(targets, c)
		}
	}
	return targets
}

func (h *Hub) resyncAll() {
	h.mu.RLock()
	clients := make([]*client, 0, len(h.clients))
	for _, c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.RUnlock()

	for _, c := range clients {
		c.scheduleResync()
	}
}

func (h *Hub) closeSession(ctx context.Context, c *client, code int, reason string) {
	if code == closeCodeSessionReplaced && !h.isReplaced(ctx, c) {
		return
	}
	c.closeWith(code, reason)
}

func (h *Hub) isReplaced(ctx context.Context, c *client) bool {
	if !c.registered.Load() {
		return false
	}
	out := h.sessions.heartbeat(ctx, h.id, []clientRef{{userID: c.userID, sessionID: c.sessionID}})
	return len(out) > 0 && out[0].err == nil && out[0].status == heartbeatReplaced
}

func sanitizeCloseCode(code int) int {
	switch {
	case code == websocket.CloseNormalClosure,
		code == websocket.CloseGoingAway,
		code == websocket.ClosePolicyViolation,
		code == websocket.CloseInternalServerErr,
		code == websocket.CloseServiceRestart,
		code == websocket.CloseTryAgainLater,
		code >= 4000 && code <= 4999:
		return code
	default:
		return websocket.ClosePolicyViolation
	}
}
