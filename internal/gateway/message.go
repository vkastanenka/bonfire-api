package gateway

import (
	"encoding/json"
)

const msgError = "gateway.error.v1"

// Message is the JSON frame exchanged with clients.
type Message struct {
	Type      string          `json:"t"`
	Data      json.RawMessage `json:"d,omitempty"`
	RequestID string          `json:"id,omitempty"`
}

func encodeMessage(msgType, requestID string, payload any) ([]byte, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return json.Marshal(Message{Type: msgType, Data: data, RequestID: requestID})
}
