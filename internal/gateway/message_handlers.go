package gateway

import "context"

const (
	msgHeartbeat       = "gateway.heartbeat.v1"
	msgHeartbeatAck    = "gateway.heartbeat_ack.v1"
	msgPresenceUpdated = "gateway.presence_updated.v1"
)

type presenceUpdate struct {
	Presence Presence `json:"presence"`
}

func RegisterMessageHandlers(r *MessageHandlers, b *Broadcaster, p *PresenceService) {
	RegisterMessageHandler(r, msgHeartbeat, func(ctx context.Context, s Sender, _ struct{}) error {
		return b.ToUserSession(ctx, s.UserID, s.SessionID, msgHeartbeatAck, struct{}{})
	})

	RegisterMessageHandler(r, msgPresenceUpdated, func(ctx context.Context, c Sender, in presenceUpdate) error {
		return p.update(ctx, c.UserID, in.Presence)
	})
}
