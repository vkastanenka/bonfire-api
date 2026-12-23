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
	errInvalidPayload = errs.InvalidArgument("GATEWAY_INVALID_MESSAGE_PAYLOAD", "Invalid message payload.")
)

// clientContext identifies the sender of a message.
type clientContext struct {
	userID    uuid.UUID
	sessionID uuid.UUID
	requestID string
}

// messageHandler processes a raw inbound message.
type messageHandler func(ctx context.Context, c *client, msg Message) error

// RegisterHandlers registers the gateway's handlers. Call it before Hub.Run.
func RegisterHandlers(h *Hub, b *Broadcaster, p *PresenceService) {
	h.registerHandler(msgHeartbeat, bindHandler(func(ctx context.Context, c clientContext, _ struct{}) error {
		return b.ToUserSession(ctx, c.userID, c.sessionID, msgHeartbeatAck, struct{}{})
	}))

	h.registerHandler(msgPresenceUpdated, bindHandler(func(ctx context.Context, c clientContext, in presenceUpdate) error {
		return p.update(ctx, c.userID, in.Presence)
	}))
}

// bindHandler adapts a typed handler into a messageHandler.
func bindHandler[T any](fn func(context.Context, clientContext, T) error) messageHandler {
	return func(ctx context.Context, c *client, msg Message) error {
		var payload T
		if len(msg.Data) > 0 && !bytes.Equal(msg.Data, []byte("null")) {
			if err := json.Unmarshal(msg.Data, &payload); err != nil {
				return invalidPayload(err)
			}
		}

		return fn(ctx, clientContext{
			userID:    c.userID,
			sessionID: c.sessionID,
			requestID: msg.RequestID,
		}, payload)
	}
}

func invalidPayload(err error) error {
	appErr := errInvalidPayload.WithCause(err)

	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) && typeErr.Field != "" {
		appErr = appErr.WithDetails(errs.NewBadRequest(
			errs.NewFieldViolation(typeErr.Field, "Wrong JSON type.", "INVALID_TYPE"),
		))
	}
	return appErr
}
