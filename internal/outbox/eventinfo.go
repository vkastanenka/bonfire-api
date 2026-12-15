package outbox

import (
	"context"

	"github.com/google/uuid"
)

type eventInfoKey struct{}

type EventInfo struct {
	ID      uuid.UUID
	Type    string
	Attempt int
}

func withEventInfo(ctx context.Context, info EventInfo) context.Context {
	return context.WithValue(ctx, eventInfoKey{}, info)
}

func EventInfoFrom(ctx context.Context) (EventInfo, bool) {
	info, ok := ctx.Value(eventInfoKey{}).(EventInfo)
	return info, ok
}
