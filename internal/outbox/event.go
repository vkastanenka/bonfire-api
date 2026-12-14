package outbox

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"time"
	"unicode/utf8"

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
	// defaultMaxAttempts is the attempt budget for new events. With the backoff
	// below, 12 attempts span roughly 25 to 50 minutes of retries, enough to
	// ride out a typical outage at an external provider. The database has no
	// default for max_attempts, so this is the single source of truth.
	defaultMaxAttempts = 12

	// maxLastErrorLen mirrors the last_error CHECK constraint.
	maxLastErrorLen = 4096
)

// Backoff bounds for retrying failed outbox events.
const (
	baseBackoff = time.Second
	maxBackoff  = 15 * time.Minute
)

// Metadata contains contextual information attached to outbox events.
type Metadata struct {
	// EventID is the outbox event's ID, set by [New]. It is stable across
	// retries and requeues, so it works as an idempotency key for external APIs.
	EventID uuid.UUID  `json:"eventId"`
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
//
// Event is plain data. State transitions (processed, failed, released) are
// applied by the [Repository] in SQL, never by mutating an Event in memory.
type Event struct {
	ID   uuid.UUID
	Type string
	// Envelope is the JSON-encoded [Envelope] holding metadata and the typed
	// payload. It is stored in the payload column.
	Envelope       []byte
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
func New[T any](eventType string, metadata Metadata, payload T, now time.Time) (*Event, error) {
	errMetadata := map[string]string{"event_type": eventType}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, ErrIDGenerateFailed.
			With(errs.Config{Metadata: errMetadata, Cause: err})
	}

	metadata.EventID = id

	envBytes, err := json.Marshal(Envelope[T]{Metadata: metadata, Payload: payload})
	if err != nil {
		return nil, ErrJSONMarshalFailed.
			With(errs.Config{Metadata: errMetadata, Cause: err})
	}

	return &Event{
		ID:            id,
		Type:          eventType,
		Envelope:      envBytes,
		MaxAttempts:   defaultMaxAttempts,
		NextAttemptAt: now,
		UpdatedAt:     now,
	}, nil
}

// backoff returns an equal-jittered exponential delay in [capped/2, capped),
// where capped is baseBackoff doubled per attempt, limited to maxBackoff. The
// shift is bounded so the duration cannot overflow, and capped is always at
// least 2*baseBackoff, so half is always positive.
func backoff(attempts int) time.Duration {
	capped := min(baseBackoff<<min(max(attempts, 1), 30), maxBackoff)
	half := capped / 2

	return half + time.Duration(rand.Int64N(int64(half)))
}

// formatLastError produces a value that satisfies the last_error CHECK constraint:
// non-blank, valid UTF-8, no NUL bytes, at most maxLastErrorLen characters.
func formatLastError(err error) *string {
	if err == nil {
		return nil
	}

	s := strings.ToValidUTF8(err.Error(), "\uFFFD")
	s = strings.ReplaceAll(s, "\x00", "")
	if strings.TrimSpace(s) == "" {
		s = "unknown error"
	}

	if utf8.RuneCountInString(s) > maxLastErrorLen {
		s = string([]rune(s)[:maxLastErrorLen-3]) + "..."
	}
	return &s
}
