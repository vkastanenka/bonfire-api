package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

var (
	// ErrInvalidHandlerPayload wraps JSON unmarshaling errors in BindHandler so
	// malformed event payloads can be classified as permanent handler failures.
	ErrInvalidHandlerPayload = errors.New("outbox: invalid handler payload")
)

// Handler processes a raw outbox event payload under taskCtx and returns an
// error if execution fails. Returning a permanent error dead letters immediately.
type Handler func(ctx context.Context, rawPayload []byte) error

// TypedHandler processes a strongly typed, unmarshaled outbox event payload.
type TypedHandler[T any] func(ctx context.Context, payload T) error

// BindHandler adapts a TypedHandler[T] into a Handler by unmarshaling the raw
// JSON payload into T before invoking fn. Unmarshal failures wrap
// ErrInvalidHandlerPayload so the worker treats bad payloads as non-retriable.
func BindHandler[T any](fn TypedHandler[T]) Handler {
	return func(ctx context.Context, rawEnvelope []byte) error {
		var p T
		if err := json.Unmarshal(rawEnvelope, &p); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidHandlerPayload, err)
		}
		return fn(ctx, p)
	}
}
