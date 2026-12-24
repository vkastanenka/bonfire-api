package gateway

import (
	"encoding/json"

	"github.com/google/uuid"
)

type closeDirective struct {
	Code   int    `json:"code"`
	Reason string `json:"reason,omitempty"`
}

type hubEvent struct {
	SessionIDs []uuid.UUID     `json:"session_ids"`
	Message    json.RawMessage `json:"message,omitempty"`
	Close      *closeDirective `json:"close,omitempty"`
}

func hubEventsChannel(hubID uuid.UUID) string {
	return "gateway:hub:" + hubID.String() + ":events:v1"
}
