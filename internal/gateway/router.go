package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"bonfire-api/internal/errs"

	"github.com/google/uuid"
)

var errInvalidPayload = errs.InvalidArgument("GATEWAY_INVALID_MESSAGE_PAYLOAD", "Invalid message payload.")

// ClientContext identifies the sender of a message.
type ClientContext struct {
	UserID    uuid.UUID
	SessionID uuid.UUID
	RequestID string
}

// messageHandler processes a raw inbound message.
type messageHandler func(ctx context.Context, c ClientContext, msg Message) error

// Router maps message types to handlers. Register every handler before
// passing the router to NewHub. It is not safe for concurrent registration.
type Router struct {
	handlers map[string]messageHandler
	frozen   bool
}

// NewRouter returns an empty Router.
func NewRouter() *Router {
	return &Router{handlers: make(map[string]messageHandler)}
}

// Handle registers a typed handler for msgType. It panics on late or
// duplicate registration.
func Handle[T any](r *Router, msgType string, fn func(context.Context, ClientContext, T) error) {
	r.register(msgType, bindHandler(fn))
}

func (r *Router) register(msgType string, handler messageHandler) {
	if r.frozen {
		panic(fmt.Sprintf("gateway router: handler for %q registered after NewHub", msgType))
	}
	if _, exists := r.handlers[msgType]; exists {
		panic(fmt.Sprintf("gateway router: handler for %q already registered", msgType))
	}
	r.handlers[msgType] = handler
}

func (r *Router) freeze() {
	r.frozen = true
}

// bindHandler adapts a typed handler into a messageHandler.
func bindHandler[T any](fn func(context.Context, ClientContext, T) error) messageHandler {
	return func(ctx context.Context, c ClientContext, msg Message) error {
		var payload T
		if len(msg.Data) > 0 && !bytes.Equal(msg.Data, []byte("null")) {
			if err := json.Unmarshal(msg.Data, &payload); err != nil {
				return invalidPayload(err)
			}
		}
		return fn(ctx, c, payload)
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
