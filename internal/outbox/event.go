package outbox

import (
	"bonfire-api/internal/errs"
	"encoding/json"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

var (
	ErrIDGenerateFailed  = errs.Internal("OUTBOX_EVENT_ID_GENERATE_FAILED", "Failed to generate outbox event ID.")
	ErrJSONMarshalFailed = errs.Internal("OUTBOX_EVENT_JSON_MARSHAL_FAILED", "Failed to marshal outbox event json payload.")
)

type Event struct {
	ID             uuid.UUID
	Type           string
	Payload        json.RawMessage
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

func New[T any](
	eventType string,
	metadata Metadata,
	payload T,
	now time.Time,
) (*Event, error) {
	errMetadata := map[string]string{"event_type": eventType}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, ErrIDGenerateFailed.
			With(errs.Config{Metadata: errMetadata, Cause: err})
	}

	env := Envelope[T]{
		Metadata: metadata,
		Payload:  payload,
	}

	envBytes, err := json.Marshal(env)
	if err != nil {
		return nil, ErrJSONMarshalFailed.
			With(errs.Config{Metadata: errMetadata, Cause: err})
	}

	return &Event{
		ID:            id,
		Type:          eventType,
		Payload:       envBytes,
		Attempts:      0,
		MaxAttempts:   defaultMaxAttempts,
		NextAttemptAt: now,
		CreatedAt:     now,
		UpdatedAt:     now,
	}, nil
}

func (e *Event) IsProcessed() bool  { return e.ProcessedAt != nil }
func (e *Event) IsDeadLetter() bool { return e.Attempts >= e.MaxAttempts }
func (e *Event) IsLocked() bool     { return e.LockedBy != nil }

func (e *Event) CanProcess(now time.Time) bool {
	if e.IsProcessed() || e.IsDeadLetter() {
		return false
	}
	return !e.NextAttemptAt.After(now)
}

// Claim updates worker lock ownership and sets the lease duration.
func (e *Event) Claim(workerID uuid.UUID, leaseExpiresAt time.Time, at time.Time) {
	e.LockedBy = &workerID
	e.LeaseExpiresAt = &leaseExpiresAt
	e.touch(at)
}

// MarkProcessed transitions the event to a completed state and clears locks.
func (e *Event) MarkProcessed(at time.Time) {
	e.ProcessedAt = &at
	e.LockedBy = nil
	e.LeaseExpiresAt = nil
	e.touch(at)
}

// MarkFailure increments attempts, records the error, calculates exponential backoff, and releases worker locks.
func (e *Event) MarkFailure(execErr error, at time.Time) {
	e.Attempts++
	e.LastError = formatLastError(execErr)
	e.LockedBy = nil
	e.LeaseExpiresAt = nil

	// Exponential backoff: 2^attempts seconds (2s, 4s, 8s, 16s, 32s...)
	backoffSec := time.Duration(1<<e.Attempts) * time.Second
	e.NextAttemptAt = at.Add(backoffSec)
	e.touch(at)
}

// MarkDeadLetter maxes out attempts, records the error, and parks the event without scheduling future attempts.
func (e *Event) MarkDeadLetter(execErr error, at time.Time) {
	e.Attempts = e.MaxAttempts
	e.LastError = formatLastError(execErr)
	e.LockedBy = nil
	e.LeaseExpiresAt = nil
	e.touch(at)
}

// RenewLease extends the worker's lock reservation time.
func (e *Event) RenewLease(newLeaseExpiresAt time.Time, at time.Time) {
	e.LeaseExpiresAt = &newLeaseExpiresAt
	e.touch(at)
}

// ReleaseLease explicitly clears worker ownership without altering retry counts or errors.
func (e *Event) ReleaseLease(at time.Time) {
	e.LockedBy = nil
	e.LeaseExpiresAt = nil
	e.touch(at)
}

func (e *Event) touch(at time.Time) {
	e.UpdatedAt = at
}

// formatLastError safely truncates UTF-8 strings so multi-byte runes aren't split across boundaries.
func formatLastError(err error) *string {
	if err == nil {
		return nil
	}
	errStr := err.Error()

	if utf8.RuneCountInString(errStr) > maxLastErrorLen {
		runes := []rune(errStr)
		errStr = string(runes[:maxLastErrorLen-3]) + "..."
	}
	return &errStr
}
