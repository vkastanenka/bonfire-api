package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

var (
	ErrInvalidPayload = errors.New("outbox: invalid payload")
)

type Handler func(ctx context.Context, rawPayload []byte) error

type TypedHandler[T any] func(ctx context.Context, payload T) error

func BindHandler[T any](fn TypedHandler[T]) Handler {
	return func(ctx context.Context, rawEnvelope []byte) error {
		var p T
		if err := json.Unmarshal(rawEnvelope, &p); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidPayload, err)
		}
		return fn(ctx, p)
	}
}
