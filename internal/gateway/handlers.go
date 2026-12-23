package gateway

import "context"

// RegisterHandlers registers the gateway's own handlers.
func RegisterHandlers(r *Router, b *Broadcaster, p *PresenceService) {
	Handle(r, msgHeartbeat, func(ctx context.Context, c ClientContext, _ struct{}) error {
		return b.ToUserSession(ctx, c.UserID, c.SessionID, msgHeartbeatAck, struct{}{})
	})

	Handle(r, msgPresenceUpdated, func(ctx context.Context, c ClientContext, in presenceUpdate) error {
		return p.update(ctx, c.UserID, in.Presence)
	})
}
