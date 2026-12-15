package outbox

import (
	"encoding/json"
	"strconv"
	"time"

	"bonfire-api/internal/errs"

	"github.com/google/uuid"
)

var (
	ErrIDGenerateFailed  = errs.Internal("OUTBOX_EVENT_ID_GENERATE_FAILED", "Failed to generate outbox event ID.")
	ErrJSONMarshalFailed = errs.Internal("OUTBOX_EVENT_JSON_MARSHAL_FAILED", "Failed to marshal outbox event json payload.")
	ErrPayloadTooLarge   = errs.Internal("OUTBOX_EVENT_PAYLOAD_TOO_LARGE", "Outbox event payload exceeds the size limit.")
)

const (
	defaultMaxAttempts = 12
	maxPayloadBytes    = 64 * 1024
)

type Metadata struct {
	TraceID string     `json:"traceId"`
	UserID  *uuid.UUID `json:"userId,omitempty"`
}

func NewMetadata(traceID string, userID *uuid.UUID) Metadata {
	return Metadata{
		TraceID: traceID,
		UserID:  userID,
	}
}

type Envelope[T any] struct {
	Metadata Metadata `json:"metadata"`
	Payload  T        `json:"payload"`
}

type Event struct {
	ID             uuid.UUID
	Type           string
	Payload        []byte
	ProcessedAt    *time.Time
	DeadLetteredAt *time.Time
	Attempts       int
	MaxAttempts    int
	NextAttemptAt  time.Time
	LastError      *string
	LockedBy       *uuid.UUID
	LeaseExpiresAt *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func New[T any](eventType string, metadata Metadata, data T) (*Event, error) {
	errMetadata := map[string]string{"event_type": eventType}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, ErrIDGenerateFailed.
			With(errs.Config{Metadata: errMetadata, Cause: err})
	}

	envBytes, err := json.Marshal(Envelope[T]{Metadata: metadata, Payload: data})
	if err != nil {
		return nil, ErrJSONMarshalFailed.
			With(errs.Config{Metadata: errMetadata, Cause: err})
	}

	if len(envBytes) > maxPayloadBytes {
		return nil, ErrPayloadTooLarge.With(errs.Config{
			Metadata: map[string]string{
				"event_type": eventType,
				"size":       strconv.Itoa(len(envBytes)),
				"max":        strconv.Itoa(maxPayloadBytes),
			},
		})
	}

	return &Event{
		ID:          id,
		Type:        eventType,
		Payload:     envBytes,
		MaxAttempts: defaultMaxAttempts,
	}, nil
}
