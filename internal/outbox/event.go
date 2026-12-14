package outbox

import (
	"encoding/json"
	"time"

	"bonfire-api/internal/errs"

	"github.com/google/uuid"
)

var (
	// ErrIDGenerateFailed indicates UUIDv7 generation failed for a new event.
	ErrIDGenerateFailed = errs.Internal("OUTBOX_EVENT_ID_GENERATE_FAILED", "Failed to generate outbox event ID.")
	// ErrJSONMarshalFailed indicates marshaling the event envelope to JSON failed.
	ErrJSONMarshalFailed = errs.Internal("OUTBOX_EVENT_JSON_MARSHAL_FAILED", "Failed to marshal outbox event json payload.")
)

const (
	// defaultMaxAttempts is the attempt budget for new events. With the worker backoff
	// 12 attempts span roughly 25 to 50 minutes of retries.
	defaultMaxAttempts = 12
)

// Metadata contains contextual information attached to outbox events.
type Metadata struct {
	TraceID string     `json:"traceId"`
	UserID  *uuid.UUID `json:"userId,omitempty"`
}

// NewMetadata constructs Metadata with the given trace ID and optional user ID.
func NewMetadata(traceID string, userID *uuid.UUID) Metadata {
	return Metadata{
		TraceID: traceID,
		UserID:  userID,
	}
}

// Envelope wraps event metadata and payload for database storage.
type Envelope[T any] struct {
	Metadata Metadata `json:"metadata"`
	Payload  T        `json:"payload"`
}

// Event is a single outbox record: a unit of deferred work persisted in the same
// transaction as the state change that caused it.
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
	UpdatedAt      time.Time
}

// New constructs an outbox Event with a UUIDv7 identifier and JSON encoded
// Envelope payload.
func New[T any](eventType string, metadata Metadata, data T, now time.Time) (*Event, error) {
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

	return &Event{
		ID:            id,
		Type:          eventType,
		Payload:       envBytes,
		MaxAttempts:   defaultMaxAttempts,
		NextAttemptAt: now,
		UpdatedAt:     now,
	}, nil
}
