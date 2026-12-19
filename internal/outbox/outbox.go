// Package outbox implements a transactional outbox on Postgres. Events are
// written in the same transaction as the domain change, then delivered to
// registered handlers by a background Worker with at-least-once semantics.
package outbox

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"bonfire-api/internal/util"

	"github.com/google/uuid"
)

const (
	maxAttemptsDefault int32 = 10        // claim budget when none is given; last attempt starts ~4-8.5 min after the first
	maxAttemptsLimit   int32 = 15        // ceiling for per-event overrides; last attempt starts ~1.6-3.1 h after the first
	maxPayloadBytes          = 16 * 1024 // serialized JSON cap; the table CHECK (100 KiB) is a looser backstop
	maxLastErrorLen          = 4096      // runes cap; matches the table CHECK
	maxTypeLen               = 100       // runes cap; matches the table CHECK
	maxTraceIDLen            = 128       // runes cap; matches the table CHECK
)

// Event is a persisted outbox row. Its state (pending, leased, processed, dead lettered)
// is derived from these fields.
type Event struct {
	ID             uuid.UUID
	Type           string          // routes the event to its handler, e.g. "email.verification.requested"
	TraceID        *string         // trace ID of the request that enqueued it
	Payload        json.RawMessage // JSON event data
	ProcessedAt    *time.Time      // set when a handler succeeded
	DeadLetteredAt *time.Time      // set when retries ran out or the failure was permanent
	Attempts       int32           // claims so far, crashes included; with LockedBy, the token that fences out stale workers
	MaxAttempts    int32           // claim budget; reaching it dead letters the event
	NextAttemptAt  time.Time       // when the event is next claimable; equals LeaseExpiresAt while leased
	LastError      *string         // most recent failure, sanitized and truncated
	LockedBy       *uuid.UUID      // worker holding the lease
	LeaseExpiresAt *time.Time      // lease deadline
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// NewEvent holds the fields a caller supplies when enqueuing an event.
type NewEvent struct {
	Type        string
	TraceID     *string
	Payload     json.RawMessage
	MaxAttempts int32
}

// NewOptions customizes Event creation in New.
type NewOptions struct {
	TraceID     string
	MaxAttempts int32
}

// New validates the event type, options, and payload, serializes data as JSON,
// and returns a NewEvent. Zero value TraceID and MaxAttempts fallback to defaults.
func New[T any](eventType string, data T, options ...NewOptions) (*NewEvent, error) {
	var opts NewOptions
	if len(options) > 0 {
		opts = options[0]
	}

	if strings.TrimSpace(eventType) == "" || utf8.RuneCountInString(eventType) > maxTypeLen {
		return nil, ErrTypeInvalid
	}

	var traceID *string
	if opts.TraceID != "" {
		if utf8.RuneCountInString(opts.TraceID) > maxTraceIDLen {
			return nil, ErrTraceIDInvalid
		}
		traceID = util.ToPtr(opts.TraceID)
	}

	maxAttempts := maxAttemptsDefault
	if opts.MaxAttempts != 0 {
		if opts.MaxAttempts < 0 || opts.MaxAttempts > maxAttemptsLimit {
			return nil, ErrMaxAttemptsInvalid
		}
		maxAttempts = opts.MaxAttempts
	}

	payload, err := json.Marshal(data)
	if err != nil {
		return nil, ErrJSONMarshalFailed.WithCause(err)
	}

	switch string(payload) {
	case "{}", "[]", "null":
		return nil, ErrPayloadEmpty
	}

	if len(payload) > maxPayloadBytes {
		return nil, ErrPayloadTooLarge
	}

	return &NewEvent{
		Type:        eventType,
		TraceID:     traceID,
		Payload:     payload,
		MaxAttempts: maxAttempts,
	}, nil
}

// Lease identifies a single claimed attempt so lease renewals, completion,
// failure recording, and lease releases can fence out stale workers.
type Lease struct {
	EventID  uuid.UUID
	WorkerID uuid.UUID
	Attempt  int32
}

// Failure describes a handler execution failure.
type Failure struct {
	Err        error
	Permanent  bool
	RetryDelay time.Duration
}

// ExhaustedEvent describes an event that DeadLetterExhausted moved to the
// dead letter state.
type ExhaustedEvent struct {
	ID          uuid.UUID
	Type        string
	TraceID     *string
	Attempts    int32
	MaxAttempts int32
	LastError   string
	Age         time.Duration
}

type eventInfoKey struct{}

// EventInfo carries metadata about the currently executing outbox event in
// handler contexts.
type EventInfo struct {
	ID      uuid.UUID
	Type    string
	Attempt int32
	TraceID *string
}

// withEventInfo attaches EventInfo to ctx.
func withEventInfo(ctx context.Context, info EventInfo) context.Context {
	return context.WithValue(ctx, eventInfoKey{}, info)
}

// EventInfoFrom extracts EventInfo from ctx.
func EventInfoFrom(ctx context.Context) (EventInfo, bool) {
	info, ok := ctx.Value(eventInfoKey{}).(EventInfo)
	return info, ok
}

// formatLastError converts err into the value stored in last_error: invalid
// UTF-8 is replaced, NUL bytes are removed, a blank message becomes "unknown
// error", and a long one is truncated to maxLastErrorLen runes.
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
	return util.ToPtr(s)
}
