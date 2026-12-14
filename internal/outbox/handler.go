package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"bonfire-api/internal/appctx"
)

var (
	// ErrInvalidPayload indicates an outbox payload could not be decoded into the
	// expected envelope or payload type. The worker treats it as permanent.
	ErrInvalidPayload = errors.New("outbox: invalid payload")
)

// Handler executes an outbox event from its raw JSON envelope bytes.
//
// Delivery is at-least-once, so handlers must be idempotent. Use a natural key
// from the payload for deduplication, and honor ctx: it is canceled when the
// handler timeout elapses or the lease is lost. A handler that ignores ctx
// stops being lease-renewed once the timeout fires, so its event may be
// retried while the original call is still running.
type Handler func(ctx context.Context, rawEnvelope []byte) error

// TypedHandler executes an outbox event with unmarshaled metadata and payload.
type TypedHandler[T any] func(ctx context.Context, meta Metadata, payload T) error

// BindHandler adapts a TypedHandler into a Handler by decoding the raw JSON
// envelope and attaching any trace ID to ctx before invoking fn.
//
// Decode failures wrap ErrInvalidPayload and are therefore permanent. Because a
// field whose type changed fails to decode, payload types must evolve
// compatibly; see the package documentation.
func BindHandler[T any](fn TypedHandler[T]) Handler {
	return func(ctx context.Context, rawEnvelope []byte) error {
		var env Envelope[T]
		if err := json.Unmarshal(rawEnvelope, &env); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidPayload, err)
		}

		if env.Metadata.TraceID != "" {
			ctx = appctx.WithTraceID(ctx, env.Metadata.TraceID)
		}

		return fn(ctx, env.Metadata, env.Payload)
	}
}
