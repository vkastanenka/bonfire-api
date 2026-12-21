package gateway

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

const (
	EventHeartbeat           = "gateway.heartbeat"
	EventHeartbeatAck        = "gateway.heartbeat_ack"
	EventUserPresenceUpdated = "user.presence_updated"
)

func RegisterEvents(h *Hub, b *Broadcaster, relationCache relationCache) {
	h.RegisterHandler(EventHeartbeat, newHeartbeatHandler(h, b))
	h.RegisterHandler(EventUserPresenceUpdated, newEventUserPresenceUpdatedHandler(b, relationCache))
}

func newHeartbeatHandler(hub *Hub, b *Broadcaster) MessageHandler {
	return BindMessageHandler(func(ctx context.Context, c ClientContext, _ struct{}) error {
		hbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()

		if err := hub.service.Heartbeat(hbCtx, hub.id, []HeartbeatEntry{{UserID: c.UserID, SessionID: c.SessionID}}); err != nil {
			slog.WarnContext(ctx, "failed to extend user cache ttl on client heartbeat",
				"user_id", c.UserID,
				"session_id", c.SessionID,
				"error", err,
			)
		}

		return b.ToUserSession(ctx, c.UserID, c.SessionID, EventHeartbeatAck, struct{}{})
	})
}

type EventUserPresenceUpdatedPayload struct {
	UserID   string `json:"userId"`
	Presence string `json:"presence"`
}

func newEventUserPresenceUpdatedHandler(b *Broadcaster, relationCache relationCache) MessageHandler {
	return BindMessageHandler(func(ctx context.Context, c ClientContext, p EventUserPresenceUpdatedPayload) error {
		targetUserID, err := uuid.Parse(p.UserID)
		if err != nil {
			return nil
		}

		if targetUserID != c.UserID {
			return nil
		}

		presence, err := ParsePresenceString(p.Presence)
		if err != nil {
			return nil
		}

		friendIDs, _, err := relationCache.GetFriendChannels(ctx, c.UserID)
		if err != nil {
			slog.WarnContext(ctx, "failed to fetch friend IDs from relation cache, broadcasting to self only",
				slog.String("user_id", c.UserID.String()),
				slog.Any("error", err),
			)
			friendIDs = nil
		}

		broadcastIDs := make([]uuid.UUID, 0, len(friendIDs)+1)
		broadcastIDs = append(broadcastIDs, c.UserID)
		broadcastIDs = append(broadcastIDs, friendIDs...)

		p.UserID = c.UserID.String()
		p.Presence = presence.String()

		return b.ToUsers(ctx, broadcastIDs, EventUserPresenceUpdated, p)
	})
}
