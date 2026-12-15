package outbox

import (
	"context"

	"github.com/google/uuid"
)

type eventInfoKey struct{}

// EventInfo identifies the event a handler is executing. ID is stable across
// retries and redeliveries, so it is the right idempotency key for external side
// effects (e.g. an Idempotency-Key header on an email send). Attempt is 1-based
// and increments on every claim.
type EventInfo struct {
	ID      uuid.UUID
	Type    string
	Attempt int
}

func withEventInfo(ctx context.Context, info EventInfo) context.Context {
	return context.WithValue(ctx, eventInfoKey{}, info)
}

// EventInfoFrom returns the event the current handler is executing.
func EventInfoFrom(ctx context.Context) (EventInfo, bool) {
	info, ok := ctx.Value(eventInfoKey{}).(EventInfo)
	return info, ok
}
