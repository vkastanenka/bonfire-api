package outbox

import (
	"context"
	"encoding/json"
	"maps"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"bonfire-api/internal/errs"
	"bonfire-api/internal/util"

	"github.com/google/uuid"
)

const (
	defaultMaxAttempts int32 = 20
	maxPayloadBytes          = 64 * 1024
	maxLastErrorLen          = 4096
	maxTypeLen               = 100
	maxTraceIDLen            = 128
)

// Event construction errors use structured error contracts so invalid event
// creation surfaces clear metadata to callers.
var (
	ErrIDGenerateFailed   = errs.Internal("OUTBOX_EVENT_ID_GENERATE_FAILED", "Failed to generate outbox event ID.")
	ErrMaxAttemptsInvalid = errs.Internal("OUTBOX_EVENT_MAX_ATTEMPTS_INVALID", "Max attempts must be greater than 0.")
	ErrTypeInvalid        = errs.Internal("OUTBOX_EVENT_TYPE_INVALID", "Event type must not be blank and must be at most 100 characters.")
	ErrTraceIDTooLong     = errs.Internal("OUTBOX_EVENT_TRACE_ID_TOO_LONG", "Trace ID must be at most 128 characters.")
	ErrJSONMarshalFailed  = errs.Internal("OUTBOX_EVENT_JSON_MARSHAL_FAILED", "Failed to marshal outbox event json payload.")
	ErrPayloadEmpty       = errs.Internal("OUTBOX_EVENT_PAYLOAD_EMPTY", "Outbox event payload must not be empty.")
	ErrPayloadTooLarge    = errs.Internal("OUTBOX_EVENT_PAYLOAD_TOO_LARGE", "Outbox event payload exceeds the size limit.")
	ErrPayloadInvalidChar = errs.Internal("OUTBOX_EVENT_PAYLOAD_INVALID_CHAR", "Outbox event payload contains a character PostgreSQL jsonb cannot store (NUL or an unpaired surrogate).")
)

// Event represents a persisted transactional outbox record across its
// pending, leased, processed, and dead-lettered states.
type Event struct {
	ID             uuid.UUID
	Type           string
	TraceID        *string
	Payload        []byte
	ProcessedAt    *time.Time
	DeadLetteredAt *time.Time
	Attempts       int32
	MaxAttempts    int32
	NextAttemptAt  time.Time
	LastError      *string
	LockedBy       *uuid.UUID
	LeaseExpiresAt *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// NewOptions customizes Event creation in New.
type NewOptions struct {
	MaxAttempts *int32
}

// New validates the event type, trace ID, options, and payload, serializes data
// as JSON, and builds a new pending Event. A traceID that is blank or cannot be
// stored as Postgres text is treated as absent. The checks guard the table
// constraints so bad input fails before reaching a domain transaction.
func New[T any](eventType, traceID string, data T, options ...NewOptions) (*Event, error) {
	var cfg NewOptions
	if len(options) > 0 {
		cfg = options[0]
	}

	if !isStorableText(eventType) || utf8.RuneCountInString(eventType) > maxTypeLen {
		return nil, ErrTypeInvalid.With(errs.Config{
			Metadata: eventErrMetadata(eventType, "", map[string]string{
				"max": strconv.Itoa(maxTypeLen),
			}),
		})
	}

	var tracePtr *string
	if !isStorableText(traceID) {
		traceID = ""
	} else {
		if n := utf8.RuneCountInString(traceID); n > maxTraceIDLen {
			return nil, ErrTraceIDTooLong.With(errs.Config{
				Metadata: eventErrMetadata(eventType, "", map[string]string{
					"length": strconv.Itoa(n),
					"max":    strconv.Itoa(maxTraceIDLen),
				}),
			})
		}
		tracePtr = util.ToPtr(traceID)
	}

	maxAttempts := defaultMaxAttempts
	if cfg.MaxAttempts != nil {
		if *cfg.MaxAttempts <= 0 {
			return nil, ErrMaxAttemptsInvalid.With(errs.Config{
				Metadata: eventErrMetadata(eventType, traceID, map[string]string{
					"max_attempts": strconv.Itoa(int(*cfg.MaxAttempts)),
				}),
			})
		}
		maxAttempts = *cfg.MaxAttempts
	}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, ErrIDGenerateFailed.With(errs.Config{
			Metadata: eventErrMetadata(eventType, traceID, nil),
			Cause:    err,
		})
	}

	payload, err := json.Marshal(data)
	if err != nil {
		return nil, ErrJSONMarshalFailed.With(errs.Config{
			Metadata: eventErrMetadata(eventType, traceID, nil),
			Cause:    err,
		})
	}

	if hasUnstorableEscape(payload) {
		return nil, ErrPayloadInvalidChar.With(errs.Config{
			Metadata: eventErrMetadata(eventType, traceID, nil),
		})
	}

	switch string(payload) {
	case "{}", "[]", "null":
		return nil, ErrPayloadEmpty.With(errs.Config{
			Metadata: eventErrMetadata(eventType, traceID, nil),
		})
	}

	if len(payload) > maxPayloadBytes {
		return nil, ErrPayloadTooLarge.With(errs.Config{
			Metadata: eventErrMetadata(eventType, traceID, map[string]string{
				"size": strconv.Itoa(len(payload)),
				"max":  strconv.Itoa(maxPayloadBytes),
			}),
		})
	}

	return &Event{
		ID:          id,
		Type:        eventType,
		TraceID:     tracePtr,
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

// Failure describes a handler execution failure passed to Repository.Fail.
type Failure struct {
	Err        error
	Permanent  bool
	RetryDelay time.Duration
}

// ExhaustedEvent describes an event that DeadLetterExhausted moved to the
// dead-letter state. It carries only what the caller needs for logging, not
// the full row (notably, not the payload).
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

// withEventInfo attaches EventInfo to ctx for downstream handlers.
func withEventInfo(ctx context.Context, info EventInfo) context.Context {
	return context.WithValue(ctx, eventInfoKey{}, info)
}

// EventInfoFrom extracts EventInfo from ctx if present.
func EventInfoFrom(ctx context.Context) (EventInfo, bool) {
	info, ok := ctx.Value(eventInfoKey{}).(EventInfo)
	return info, ok
}

// eventErrMetadata builds a metadata map carrying event correlation fields and
// any error-specific attributes.
func eventErrMetadata(eventType, traceID string, extra map[string]string) map[string]string {
	meta := make(map[string]string, 2+len(extra))
	meta["event_type"] = eventType
	if traceID != "" {
		meta["trace_id"] = traceID
	}
	maps.Copy(meta, extra)
	return meta
}

// isStorableText reports whether s is non-blank and valid for a Postgres text column.
func isStorableText(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// hasUnstorableEscape reports whether valid JSON b contains a \u escape that
// jsonb rejects: \u0000, or a surrogate half without its partner. Go's encoder
// emits these only for json.RawMessage and custom MarshalJSON output.
func hasUnstorableEscape(b []byte) bool {
	for i := 0; i < len(b)-1; i++ {
		if b[i] != '\\' {
			continue
		}

		r, ok := unicodeEscape(b, i)
		if !ok {
			i++ // some other escape: skip the escaped character, such as the second backslash in \\
			continue
		}

		switch {
		case r == 0, r >= 0xDC00 && r <= 0xDFFF: // NUL, or a low surrogate with no high before it
			return true
		case r >= 0xD800 && r <= 0xDBFF: // a high surrogate must be followed by a low one
			lo, ok := unicodeEscape(b, i+6)
			if !ok || lo < 0xDC00 || lo > 0xDFFF {
				return true
			}
			i += 11 // consumed both halves of the pair
		default:
			i += 5 // consumed one \uXXXX
		}
	}
	return false
}

// unicodeEscape parses the \uXXXX escape starting at b[i].
func unicodeEscape(b []byte, i int) (uint32, bool) {
	if i+6 > len(b) || b[i] != '\\' || b[i+1] != 'u' {
		return 0, false
	}
	v, err := strconv.ParseUint(string(b[i+2:i+6]), 16, 32)
	return uint32(v), err == nil
}

// formatLastError sanitizes err for PostgreSQL storage and truncates long
// messages to maxLastErrorLen runes.
func formatLastError(err error) *string {
	if err == nil {
		return nil
	}

	// Replace invalid UTF-8 sequences and strip NUL bytes so Postgres text
	// columns never reject error strings.
	s := strings.ToValidUTF8(err.Error(), "\uFFFD")
	s = strings.ReplaceAll(s, "\x00", "")
	if strings.TrimSpace(s) == "" {
		s = "unknown error"
	}

	if utf8.RuneCountInString(s) > maxLastErrorLen {
		// Reserve 3 runes for the ellipsis so total length stays within the limit.
		s = string([]rune(s)[:maxLastErrorLen-3]) + "..."
	}
	return util.ToPtr(s)
}
