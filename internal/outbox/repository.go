package outbox

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"bonfire-api/internal/db"
	"bonfire-api/internal/errs"

	"github.com/google/uuid"
)

var (
	ErrNotFound  = errs.NotFound("OUTBOX_EVENT_NOT_FOUND", "Outbox event not found.")
	ErrLeaseLost = errors.New("outbox: lease lost")
)

var (
	maxLastErrorLen = 4096
)

var dbErrors = db.ErrorMapper{
	NotFound: ErrNotFound,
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

type Repository struct {
	store *db.Store
}

func NewRepository(store *db.Store) *Repository {
	return &Repository{store: store}
}

func (r *Repository) Create(ctx context.Context, e *Event) error {
	err := r.store.OutboxEventCreate(ctx, db.OutboxEventCreateParams{
		ID:          e.ID,
		Type:        e.Type,
		Payload:     e.Payload,
		MaxAttempts: int32(e.MaxAttempts),
	})
	if err != nil {
		return dbErrors.Map(err)
	}

	return nil
}

func (r *Repository) CreateBatch(ctx context.Context, events []*Event) error {
	if len(events) == 0 {
		return nil
	}

	params := make([]db.OutboxEventCreateBatchParams, len(events))
	for i, e := range events {
		params[i] = db.OutboxEventCreateBatchParams{
			ID:          e.ID,
			Type:        e.Type,
			Payload:     e.Payload,
			MaxAttempts: int32(e.MaxAttempts),
		}
	}

	if _, err := r.store.OutboxEventCreateBatch(ctx, params); err != nil {
		return dbErrors.Map(err)
	}

	return nil
}

type ExhaustedEvent struct {
	ID          uuid.UUID
	Type        string
	Attempts    int
	MaxAttempts int
	LastError   string
	Age         time.Duration
}

func (r *Repository) DeadLetterExhausted(ctx context.Context, limit int) ([]ExhaustedEvent, error) {
	rows, err := r.store.OutboxEventDeadLetterExhausted(ctx, int32(limit))
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	out := make([]ExhaustedEvent, len(rows))
	for i, row := range rows {
		out[i] = ExhaustedEvent{
			ID:          row.ID,
			Type:        row.Type,
			Attempts:    int(row.Attempts),
			MaxAttempts: int(row.MaxAttempts),
			LastError:   deref(row.LastError),
			Age:         time.Duration(row.AgeSeconds * float64(time.Second)),
		}
	}

	return out, nil
}

// deref returns the value pointed to by p, or the zero value of T if p is nil.
func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

func (r *Repository) ClaimPending(
	ctx context.Context,
	workerID uuid.UUID,
	leaseDuration time.Duration,
	types []string,
	limit int,
) ([]*Event, error) {
	rows, err := r.store.OutboxEventClaimPending(ctx, db.OutboxEventClaimPendingParams{
		WorkerID:     workerID,
		LeaseSeconds: leaseDuration.Seconds(),
		Types:        types,
		LimitVal:     int32(limit),
	})
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return eventsFromRows(rows), nil
}

func (r *Repository) MarkProcessed(ctx context.Context, l Lease) (time.Duration, error) {
	rows, err := r.store.OutboxEventMarkProcessed(ctx, db.OutboxEventMarkProcessedParams{
		ID:       l.EventID,
		WorkerID: l.WorkerID,
		Attempt:  int32(l.Attempt),
	})
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	if len(rows) == 0 {
		return 0, ErrLeaseLost
	}

	return time.Duration(rows[0] * float64(time.Second)), nil
}

func (r *Repository) Fail(ctx context.Context, l Lease, f Failure) (deadLettered bool, err error) {
	rows, err := r.store.OutboxEventFail(ctx, db.OutboxEventFailParams{
		ID:                l.EventID,
		WorkerID:          l.WorkerID,
		Attempt:           int32(l.Attempt),
		RetryDelaySeconds: f.RetryDelay.Seconds(),
		LastError:         formatLastError(f.Err),
		Permanent:         f.Permanent,
	})
	if err != nil {
		return false, dbErrors.Map(err)
	}

	if len(rows) == 0 {
		return false, ErrLeaseLost
	}

	return rows[0], nil
}

func (r *Repository) RenewLease(ctx context.Context, l Lease, leaseDuration time.Duration) error {
	n, err := r.store.OutboxEventRenewLease(ctx, db.OutboxEventRenewLeaseParams{
		ID:           l.EventID,
		WorkerID:     l.WorkerID,
		Attempt:      int32(l.Attempt),
		LeaseSeconds: leaseDuration.Seconds(),
	})
	if err != nil {
		return dbErrors.Map(err)
	}

	return leaseResult(n)
}

func (r *Repository) ReleaseLease(ctx context.Context, l Lease) error {
	n, err := r.store.OutboxEventReleaseLease(ctx, db.OutboxEventReleaseLeaseParams{
		ID:       l.EventID,
		WorkerID: l.WorkerID,
		Attempt:  int32(l.Attempt),
	})
	if err != nil {
		return dbErrors.Map(err)
	}

	return leaseResult(n)
}

func (r *Repository) DeleteProcessedBatch(ctx context.Context, retention time.Duration, limit int) (int64, error) {
	n, err := r.store.OutboxEventDeleteProcessedBatch(ctx, db.OutboxEventDeleteProcessedBatchParams{
		RetentionSeconds: retention.Seconds(),
		LimitVal:         int32(limit),
	})
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return n, nil
}

func (r *Repository) DeleteDeadLetteredBatch(ctx context.Context, retention time.Duration, limit int) (int64, error) {
	n, err := r.store.OutboxEventDeleteDeadLetteredBatch(ctx, db.OutboxEventDeleteDeadLetteredBatchParams{
		RetentionSeconds: retention.Seconds(),
		LimitVal:         int32(limit),
	})
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return n, nil
}

func (r *Repository) OldestDueAge(ctx context.Context) (time.Duration, error) {
	secs, err := r.store.OutboxEventOldestDueLag(ctx)
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return time.Duration(secs * float64(time.Second)), nil
}

func leaseResult(rowsAffected int64) error {
	if rowsAffected == 0 {
		return ErrLeaseLost
	}

	return nil
}

func eventFromRow(row db.OutboxEvent) *Event {
	return &Event{
		ID:             row.ID,
		Type:           row.Type,
		Payload:        row.Payload,
		ProcessedAt:    row.ProcessedAt,
		DeadLetteredAt: row.DeadLetteredAt,
		Attempts:       int(row.Attempts),
		MaxAttempts:    int(row.MaxAttempts),
		NextAttemptAt:  row.NextAttemptAt,
		LastError:      row.LastError,
		LockedBy:       row.LockedBy,
		LeaseExpiresAt: row.LeaseExpiresAt,
		CreatedAt:      row.CreatedAt,
		UpdatedAt:      row.UpdatedAt,
	}
}

func eventsFromRows(rows []db.OutboxEvent) []*Event {
	events := make([]*Event, len(rows))
	for i, row := range rows {
		events[i] = eventFromRow(row)
	}
	return events
}

var ErrEventTypeRequired = errors.New("outbox: event type is required")

type DeadLetter struct {
	ID             uuid.UUID
	Type           string
	Attempts       int
	MaxAttempts    int
	LastError      *string
	DeadLetteredAt *time.Time
}

func (r *Repository) ListDeadLettered(ctx context.Context, eventType string, limit int) ([]DeadLetter, error) {
	rows, err := r.store.OutboxEventListDeadLettered(ctx, db.OutboxEventListDeadLetteredParams{
		EventType: optionalString(eventType),
		LimitVal:  int32(limit),
	})
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	out := make([]DeadLetter, len(rows))
	for i, row := range rows {
		out[i] = DeadLetter{
			ID:             row.ID,
			Type:           row.Type,
			Attempts:       int(row.Attempts),
			MaxAttempts:    int(row.MaxAttempts),
			LastError:      row.LastError,
			DeadLetteredAt: row.DeadLetteredAt,
		}
	}

	return out, nil
}

func (r *Repository) CountDeadLettered(ctx context.Context, eventType string) (int64, error) {
	n, err := r.store.OutboxEventCountDeadLettered(ctx, optionalString(eventType))
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return n, nil
}

func (r *Repository) RequeueDeadLetter(ctx context.Context, id uuid.UUID) error {
	n, err := r.store.OutboxEventRequeueDeadLetter(ctx, id)
	if err != nil {
		return dbErrors.Map(err)
	}

	if n == 0 {
		return ErrNotFound
	}

	return nil
}

func (r *Repository) RequeueDeadLetteredByType(ctx context.Context, eventType string) (int64, error) {
	if eventType == "" {
		return 0, ErrEventTypeRequired
	}

	n, err := r.store.OutboxEventRequeueDeadLetteredByType(ctx, eventType)
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return n, nil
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
