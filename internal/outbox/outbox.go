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
	"bonfire-api/internal/utils"

	"github.com/google/uuid"
)

var (
	ErrIDGenerateFailed   = errs.Internal("OUTBOX_EVENT_ID_GENERATE_FAILED", "Failed to generate outbox event ID.")
	ErrMaxAttemptsInvalid = errs.Internal("OUTBOX_EVENT_MAX_ATTEMPTS_INVALID", "Max attempts must be greater than 0.")
	ErrJSONMarshalFailed  = errs.Internal("OUTBOX_EVENT_JSON_MARSHAL_FAILED", "Failed to marshal outbox event json payload.")
	ErrPayloadTooLarge    = errs.Internal("OUTBOX_EVENT_PAYLOAD_TOO_LARGE", "Outbox event payload exceeds the size limit.")
)

const (
	defaultMaxAttempts int32 = 12
	maxPayloadBytes          = 64 * 1024
	maxLastErrorLen          = 4096
)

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

type NewOptions struct {
	MaxAttempts *int32
}

func New[T any](eventType, traceID string, data T, options ...NewOptions) (*Event, error) {
	var cfg NewOptions
	if len(options) > 0 {
		cfg = options[0]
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

	envBytes, err := json.Marshal(data)
	if err != nil {
		return nil, ErrJSONMarshalFailed.With(errs.Config{
			Metadata: eventErrMetadata(eventType, traceID, nil),
			Cause:    err,
		})
	}

	if len(envBytes) > maxPayloadBytes {
		return nil, ErrPayloadTooLarge.With(errs.Config{
			Metadata: eventErrMetadata(eventType, traceID, map[string]string{
				"size": strconv.Itoa(len(envBytes)),
				"max":  strconv.Itoa(maxPayloadBytes),
			}),
		})
	}

	var tracePtr *string
	if traceID != "" {
		v := traceID
		tracePtr = &v
	}

	return &Event{
		ID:          id,
		Type:        eventType,
		TraceID:     tracePtr,
		Payload:     envBytes,
		MaxAttempts: maxAttempts,
	}, nil
}

func eventErrMetadata(eventType, traceID string, extra map[string]string) map[string]string {
	meta := make(map[string]string, 2+len(extra))
	meta["event_type"] = eventType
	if traceID != "" {
		meta["trace_id"] = traceID
	}
	maps.Copy(meta, extra)
	return meta
}

type Lease struct {
	EventID  uuid.UUID
	WorkerID uuid.UUID
	Attempt  int32
}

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
	// LastError is the stored reason after the update: "lease expired on final
	// attempt", followed by the previous handler error when there was one.
	LastError string
	// Age is how long the event existed before it was dead-lettered, computed by
	// the database clock (now() - created_at) so it never mixes app and DB time.
	Age time.Duration
}

type eventInfoKey struct{}

type EventInfo struct {
	ID      uuid.UUID
	Type    string
	Attempt int32
	TraceID *string
}

func withEventInfo(ctx context.Context, info EventInfo) context.Context {
	return context.WithValue(ctx, eventInfoKey{}, info)
}

func EventInfoFrom(ctx context.Context) (EventInfo, bool) {
	info, ok := ctx.Value(eventInfoKey{}).(EventInfo)
	return info, ok
}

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
	return utils.ToPtr(s)
}
