package gateway

import (
	"encoding/json"

	"github.com/google/uuid"
)

// closeDirective tells a hub to close sessions.
type closeDirective struct {
	Code   int    `json:"code"`
	Reason string `json:"reason,omitempty"`
}

// hubEvent is the pub/sub message sent to one hub. It carries either a
// Message to deliver or a Close directive.
type hubEvent struct {
	SessionIDs []uuid.UUID     `json:"session_ids"`
	Message    json.RawMessage `json:"message,omitempty"`
	Close      *closeDirective `json:"close,omitempty"`
}

// hubEventsChannel returns the pub/sub channel for a hub.
func hubEventsChannel(hubID uuid.UUID) string {
	return "gateway:hub:" + hubID.String() + ":events:v1"
}
