package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

var (
	ErrInvalidHandlerPayload = errors.New("outbox: invalid handler payload")
)

type Handler func(ctx context.Context, rawPayload []byte) error

type TypedHandler[T any] func(ctx context.Context, payload T) error

func BindHandler[T any](fn TypedHandler[T]) Handler {
	return func(ctx context.Context, rawEnvelope []byte) error {
		var p T
		if err := json.Unmarshal(rawEnvelope, &p); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidHandlerPayload, err)
		}
		return fn(ctx, p)
	}
}
