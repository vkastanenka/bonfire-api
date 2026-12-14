package outbox

import (
	"bonfire-api/internal/appctx"
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

var (
	// ErrInvalidPayload indicates an outbox payload could not be decoded into the
	// expected envelope or payload type.
	ErrInvalidPayload = errors.New("outbox: invalid payload")
)

// Handler executes an outbox event from its raw JSON envelope bytes.
type Handler func(ctx context.Context, rawPayload []byte) error

// TypedHandler executes an outbox event with unmarshaled metadata and payload.
type TypedHandler[T any] func(ctx context.Context, meta Metadata, payload T) error

// BindHandler adapts a TypedHandler into a Handler by decoding the raw JSON
// envelope and attaching any trace ID to ctx before invoking fn.
func BindHandler[T any](fn TypedHandler[T]) Handler {
	return func(ctx context.Context, rawPayload []byte) error {
		var env Envelope[T]
		if err := json.Unmarshal(rawPayload, &env); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidPayload, err)
		}

		if env.Metadata.TraceID != "" {
			ctx = appctx.WithTraceID(ctx, env.Metadata.TraceID)
		}

		return fn(ctx, env.Metadata, env.Payload)
	}
}
