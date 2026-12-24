package outbox

import (
	"context"
	"encoding/json"
	"fmt"
)

// Handler processes the raw JSON payload of an outbox event.
type Handler func(ctx context.Context, rawPayload []byte) error

// TypedHandler processes a decoded outbox event payload.
type TypedHandler[T any] func(ctx context.Context, payload T) error

// BindHandler adapts fn into a Handler by decoding the JSON payload into T.
func BindHandler[T any](fn TypedHandler[T]) Handler {
	return func(ctx context.Context, rawPayload []byte) error {
		var p T
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidHandlerPayload, err)
		}
		return fn(ctx, p)
	}
}
