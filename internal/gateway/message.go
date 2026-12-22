package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"bonfire-api/internal/errs"

	"github.com/google/uuid"
)

var (
	// ErrInvalidPayload means an inbound frame's payload fails validation or unmarshaling.
	ErrInvalidPayload = errs.InvalidArgument("INVALID_PAYLOAD", "Payload is malformed.")
)

// ClientContext contains metadata about the frame and the connection that sent it.
type ClientContext struct {
	UserID    uuid.UUID
	SessionID uuid.UUID
	RequestID string
}

// Message defines the JSON wire format for incoming and outgoing gateway frames.
type Message struct {
	Type      string          `json:"t"`
	Data      json.RawMessage `json:"d,omitempty"`
	RequestID string          `json:"id,omitempty"`
}

// MessageHandler is the raw frame handler stored in Hub.handlers.
type MessageHandler func(ctx context.Context, client *client, msg Message) error

// TypedMessageHandler processes strongly typed gateway payloads with client context.
type TypedMessageHandler[T any] func(ctx context.Context, client ClientContext, payload T) error

// BindMessageHandler adapts a TypedMessageHandler into a MessageHandler.
func BindMessageHandler[T any](fn TypedMessageHandler[T]) MessageHandler {
	return func(ctx context.Context, client *client, msg Message) error {
		var payload T
		if len(msg.Data) > 0 && !bytes.Equal(msg.Data, []byte("null")) {
			if err := json.Unmarshal(msg.Data, &payload); err != nil {
				return invalidPayload(err)
			}
		}

		return fn(ctx, ClientContext{
			UserID:    client.userID,
			SessionID: client.sessionID,
			RequestID: msg.RequestID,
		}, payload)
	}
}

func invalidPayload(err error) error {
	appErr := ErrInvalidPayload.WithCause(err)

	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) && typeErr.Field != "" {
		appErr = appErr.WithDetails(errs.NewBadRequest(
			errs.NewFieldViolation(typeErr.Field, "Wrong JSON type.", "INVALID_TYPE"),
		))
	}
	return appErr
}
