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

// Backoff bounds for retrying failed outbox events.
const (
	baseBackoff = time.Second
	maxBackoff  = 15 * time.Minute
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

// Event represents a transactional outbox.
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

// New constructs an outbox Event with a UUIDv7 identifier and JSON encoded
// Envelope payload.
func New[T any](eventType string, metadata Metadata, payload T, now time.Time) (*Event, error) {
	errMetadata := map[string]string{"event_type": eventType}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, ErrIDGenerateFailed.
			With(errs.Config{Metadata: errMetadata, Cause: err})
	}

	envBytes, err := json.Marshal(Envelope[T]{Metadata: metadata, Payload: payload})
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
		CreatedAt:     now,
		UpdatedAt:     now,
	}, nil
}

// IsProcessed reports whether the event has completed processing.
func (e *Event) IsProcessed() bool { return e.ProcessedAt != nil }

// IsDeadLetter reports whether the event has been moved to the dead letter state.
func (e *Event) IsDeadLetter() bool { return e.DeadLetteredAt != nil }

// IsLocked reports whether a worker currently holds an active lease on the event.
func (e *Event) IsLocked() bool { return e.LockedBy != nil }

// AttemptsExhausted reports whether the event has reached or exceeded MaxAttempts.
func (e *Event) AttemptsExhausted() bool { return e.Attempts >= e.MaxAttempts }

// CanProcess reports whether the event is eligible to be processed at time now.
func (e *Event) CanProcess(now time.Time) bool {
	if e.IsProcessed() || e.IsDeadLetter() || e.AttemptsExhausted() {
		return false
	}
	return !e.NextAttemptAt.After(now)
}

// markProcessed completes the event and clears the lease.
func (e *Event) markProcessed(at time.Time) {
	e.ProcessedAt = &at
	e.clearLease()
	e.touch(at)
}

// markFailure records the error and releases the lease. The event is dead lettered
// if the error is permanent or attempts are used up. If not, the retry is scheduled
// with exponential backoff.
func (e *Event) markFailure(execErr error, permanent bool, at time.Time) {
	e.LastError = formatLastError(execErr)
	e.clearLease()

	if permanent || e.AttemptsExhausted() {
		e.DeadLetteredAt = &at
	} else {
		e.NextAttemptAt = at.Add(backoff(e.Attempts))
	}
	e.touch(at)
}

// renewLease extends the lease and tracks the lease deadline.
func (e *Event) renewLease(newLeaseExpiresAt, at time.Time) {
	e.LeaseExpiresAt = &newLeaseExpiresAt
	e.NextAttemptAt = newLeaseExpiresAt
	e.touch(at)
}

// releaseLease is for events that were claimed but never started. The attempt is
// refunded because the handler never ran.
func (e *Event) releaseLease(at time.Time) {
	e.Attempts = max(e.Attempts-1, 0)
	e.NextAttemptAt = at
	e.clearLease()
	e.touch(at)
}

// clearLease removes worker ownership and lease expiration from the event.
func (e *Event) clearLease() {
	e.LockedBy = nil
	e.LeaseExpiresAt = nil
}

// touch updates UpdatedAt to at.
func (e *Event) touch(at time.Time) { e.UpdatedAt = at }

// backoff returns an equal-jittered exponential backoff in [capped/2, capped),
// scaled by attempts and capped at maxBackoff.
func backoff(attempts int) time.Duration {
	d := baseBackoff << min(max(attempts, 1), 30)
	capped := min(d, maxBackoff)
	if capped <= 0 {
		return 0
	}
	half := capped / 2
	if half <= 0 {
		return 0
	}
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
