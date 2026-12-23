package gateway

import (
	"bonfire-api/internal/errs"
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
)

var (
	errInvalidMessagePayload = errs.InvalidArgument("GATEWAY_INVALID_MESSAGE_PAYLOAD", "Invalid message payload.")
)

type Sender struct {
	UserID    uuid.UUID
	SessionID uuid.UUID
	RequestID string

	reply func([]byte) bool
}

// Reply sends a message to the requesting connection with its request ID.
func (s Sender) Reply(msgType string, payload any) error {
	frame, err := encodeMessage(msgType, s.RequestID, payload)
	if err != nil {
		return fmt.Errorf("gateway: encode %s reply: %w", msgType, err)
	}
	s.reply(frame) // enqueue handles slow or closed clients
	return nil
}

type typedMessageHandler[T any] func(ctx context.Context, from Sender, payload T) error
type messageHandler func(ctx context.Context, from Sender, data json.RawMessage) error
type getMessageHandler func(msgType string) (messageHandler, bool)

// MessageHandlers maps message types to their handlers.
type MessageHandlers struct {
	store  map[string]messageHandler
	frozen bool
}

// NewMessageHandlers returns an empty MessageHandlers.
func NewMessageHandlers() *MessageHandlers {
	return &MessageHandlers{store: make(map[string]messageHandler)}
}

// register stores handler under msgType, panicking if frozen or already registered.
func (h *MessageHandlers) register(msgType string, handler messageHandler) {
	if h.frozen {
		panic(fmt.Sprintf("gateway: handler for %q registered after NewHub", msgType))
	}
	if _, exists := h.store[msgType]; exists {
		panic(fmt.Sprintf("gateway: handler for %q already registered", msgType))
	}
	h.store[msgType] = handler
}

// get returns the handler registered for msgType, if any.
func (h *MessageHandlers) get(msgType string) (messageHandler, bool) {
	handler, ok := h.store[msgType]
	return handler, ok
}

// freeze prevents any further handler registrations.
func (h *MessageHandlers) freeze() {
	h.frozen = true
}

// RegisterMessageHandler registers a typed handler for msgType.
func RegisterMessageHandler[T any](h *MessageHandlers, msgType string, fn typedMessageHandler[T]) {
	h.register(msgType, bindMessageHandler(fn))
}

// bindMessageHandler adapts a typed handler into a messageHandler. A missing
// or null payload leaves T at its zero value.
func bindMessageHandler[T any](fn typedMessageHandler[T]) messageHandler {
	return func(ctx context.Context, from Sender, data json.RawMessage) error {
		var payload T
		if len(data) > 0 {
			if err := json.Unmarshal(data, &payload); err != nil {
				return errInvalidMessagePayload.WithCause(err)
			}
		}
		return fn(ctx, from, payload)
	}
}
