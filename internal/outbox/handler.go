package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"bonfire-api/internal/appctx"
)

var (
	ErrInvalidPayload = errors.New("outbox: invalid payload")
)

type Handler func(ctx context.Context, rawEnvelope []byte) error

type TypedHandler[T any] func(ctx context.Context, meta Metadata, payload T) error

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
