package gateway

import "encoding/json"

// Message types.
const (
	msgError           = "ERROR"
	msgHeartbeat       = "gateway.heartbeat"
	msgHeartbeatAck    = "gateway.heartbeat_ack"
	msgPresenceUpdated = "user.presence_updated"
)

// Message is the JSON frame exchanged with clients.
type Message struct {
	Type      string          `json:"t"`
	Data      json.RawMessage `json:"d,omitempty"`
	RequestID string          `json:"id,omitempty"`
}

type presenceUpdate struct {
	Presence Presence `json:"presence"`
}

// encodeMessage builds a wire frame carrying payload as its data.
func encodeMessage(msgType, requestID string, payload any) ([]byte, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return json.Marshal(Message{Type: msgType, Data: data, RequestID: requestID})
}
