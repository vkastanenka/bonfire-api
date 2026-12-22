package gateway

import (
	"context"
	"log/slog"
	"time"
)

/*
TODO: Refactor implementation
*/

const (
	EventHeartbeat           = "gateway.heartbeat"
	EventHeartbeatAck        = "gateway.heartbeat_ack"
	EventUserPresenceUpdated = "user.presence_updated"
)

func RegisterEvents(h *Hub, b *Broadcaster, relationCache relationCache) {
	h.RegisterHandler(EventHeartbeat, newHeartbeatHandler(h, b))
	h.RegisterHandler(EventUserPresenceUpdated, newEventUserPresenceUpdatedHandler(h, b, relationCache))
}

func newHeartbeatHandler(hub *Hub, b *Broadcaster) MessageHandler {
	return BindMessageHandler(func(ctx context.Context, c ClientContext, _ struct{}) error {
		hbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()

		o := hub.service.Heartbeat(hbCtx, hub.id, []HeartbeatEntry{{UserID: c.UserID, SessionID: c.SessionID}})[0]
		if o.Err != nil {
			slog.WarnContext(ctx, "failed to extend user cache ttl on client heartbeat",
				"user_id", c.UserID,
				"session_id", c.SessionID,
				"error", o.Err,
			)
		}

		return b.ToUserSession(ctx, c.UserID, c.SessionID, EventHeartbeatAck, struct{}{})
	})
}

type presenceUpdate struct {
	Presence Presence `json:"presence"`
}

func newEventUserPresenceUpdatedHandler(hub *Hub, b *Broadcaster, relationCache relationCache) MessageHandler {
	return BindMessageHandler(func(ctx context.Context, c ClientContext, p presenceUpdate) error {
		return hub.service.UpdatePresence(ctx, c.UserID, p.Presence)
	})
}
