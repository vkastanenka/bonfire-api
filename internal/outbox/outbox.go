package outbox

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"bonfire-api/internal/errs"

	"github.com/google/uuid"
)

const (
	defaultMaxAttempts = 12
	maxPayloadBytes    = 64 * 1024
	maxLastErrorLen    = 4096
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

type Lease struct {
	EventID  uuid.UUID
	WorkerID uuid.UUID
	Attempt  int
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
	Attempts    int
	MaxAttempts int
	// LastError is the stored reason after the update: "lease expired on final
	// attempt", followed by the previous handler error when there was one.
	LastError string
	// Age is how long the event existed before it was dead-lettered, computed by
	// the database clock (now() - created_at) so it never mixes app and DB time.
	Age time.Duration
}

type DeadLetter struct {
	ID             uuid.UUID
	Type           string
	Attempts       int
	MaxAttempts    int
	LastError      *string
	DeadLetteredAt *time.Time
}

type eventInfoKey struct{}

type EventInfo struct {
	ID      uuid.UUID
	Type    string
	Attempt int
}

func withEventInfo(ctx context.Context, info EventInfo) context.Context {
	return context.WithValue(ctx, eventInfoKey{}, info)
}

func EventInfoFrom(ctx context.Context) (EventInfo, bool) {
	info, ok := ctx.Value(eventInfoKey{}).(EventInfo)
	return info, ok
}

// deref returns the value pointed to by p, or the zero value of T if p is nil.
func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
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
	return &s
}

func optionalString(s string) *string {
	if s == "" {
		return nil
	}

	return &s
}
