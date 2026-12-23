package gateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"bonfire-api/internal/redisx"
	"bonfire-api/internal/util"

	"github.com/gorilla/websocket"
)

const (
	resyncSpread    = 5 * time.Second
	resubscribeBase = 500 * time.Millisecond
	resubscribeMax  = 30 * time.Second
)

// subscribeLoop keeps the hub subscribed to its events channel until ctx ends.
func (h *Hub) subscribeLoop(ctx context.Context) {
	attempt := 0
	for ctx.Err() == nil {
		sub, err := h.pubsub.Subscribe(ctx, hubEventsChannel(h.id))
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			attempt++
			delay := util.Backoff(attempt, resubscribeBase, resubscribeMax)
			slog.ErrorContext(ctx, "failed to subscribe to hub events",
				"hub_id", h.id, "attempt", attempt,
				"retry_in", delay.Round(time.Millisecond), "error", err)
			if !util.SleepCtx(ctx, delay) {
				return
			}
			continue
		}

		attempt = 0
		slog.InfoContext(ctx, "subscribed to hub events", "hub_id", h.id)

		h.resyncAll() // Clients connected while unsubscribed may have missed events.
		h.listen(ctx, sub)

		if err := sub.Close(); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "failed to close subscription", "hub_id", h.id, "error", err)
		}

		if !util.SleepCtx(ctx, resubscribeBase) {
			return
		}
	}
}

// listen delivers events until ctx is canceled or the subscription closes.
func (h *Hub) listen(ctx context.Context, sub *redisx.Subscription) {
	ch := sub.Channel()

	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch:
			if !ok {
				if ctx.Err() == nil {
					slog.WarnContext(ctx, "hub subscription closed", "hub_id", h.id)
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

// resyncAll closes every client, spread over time, so each refetches state.
func (h *Hub) resyncAll() {
	h.mu.RLock()
	defer h.mu.RUnlock()

	for _, c := range h.clients {
		time.AfterFunc(util.Jitter(resyncSpread, resyncSpread), func() {
			c.closeWith(closeCodeResync, "resync")
		})
	}
}

// deliver applies one hub event to the local sessions it targets.
func (h *Hub) deliver(ctx context.Context, payload string) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "recovered panic delivering hub event", "hub_id", h.id, "panic", r)
		}
	}()

	var event hubEvent
	if err := json.Unmarshal([]byte(payload), &event); err != nil {
		slog.ErrorContext(ctx, "failed to unmarshal hub event", "hub_id", h.id, "error", err)
		return
	}
	if event.Close == nil && len(event.Message) == 0 {
		return
	}

	h.mu.RLock()
	defer h.mu.RUnlock()

	for _, sessionID := range event.SessionIDs {
		c, ok := h.clients[sessionID]
		if !ok {
			continue
		}
		if event.Close != nil {
			code, reason := sanitizeCloseCode(event.Close.Code), event.Close.Reason
			go func() {
				if code == closeCodeSessionReplaced {
					if !c.registered.Load() {
						return // Still registering; this close is likely stale.
					}
					out := h.sessions.heartbeat(ctx, h.id, []heartbeatEntry{{userID: c.userID, sessionID: c.sessionID}})
					if out[0].err != nil || out[0].status != heartbeatReplaced {
						return // The regular heartbeat will catch a missed replacement.
					}
				}
				c.closeWith(code, reason)
			}()
			continue
		}
		c.enqueue(event.Message) // Never blocks.
	}
}

// sanitizeCloseCode restricts codes to ones that may be sent on the wire.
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
