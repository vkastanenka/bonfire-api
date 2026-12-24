package gateway

import (
	"context"
)

const (
	msgReady           = "gateway.ready.v1"
	msgHeartbeat       = "gateway.heartbeat.v1"
	msgHeartbeatAck    = "gateway.heartbeat_ack.v1"
	msgPresenceUpdated = "gateway.presence_updated.v1"
)

type presenceUpdateIn struct {
	Presence Presence `json:"presence"`
}

func RegisterMessageHandlers(r *MessageHandlers, p *PresenceService) {
	RegisterMessageHandler(r, msgHeartbeat, func(_ context.Context, s Sender, _ struct{}) error {
		return s.Reply(msgHeartbeatAck, struct{}{})
	})

	RegisterMessageHandler(r, msgPresenceUpdated, func(ctx context.Context, c Sender, in presenceUpdateIn) error {
		return p.update(ctx, c.UserID, in.Presence)
	})
}
