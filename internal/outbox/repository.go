package outbox

import (
	"context"
	"errors"
	"time"

	"bonfire-api/internal/db"
	"bonfire-api/internal/util"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	maxCreateManyItems       = 3
	maxClaimLimit      int32 = 12
)

var dbErrors = db.ErrorMapper{}

type Repository struct {
	store *db.Store
}

func NewRepository(store *db.Store) *Repository {
	return &Repository{store: store}
}

// Create inserts one pending event.
func (r *Repository) Create(ctx context.Context, e *NewEvent) error {
	err := r.store.OutboxEventCreate(ctx, db.OutboxEventCreateParams{
		Type:        e.Type,
		TraceID:     e.TraceID,
		Payload:     e.Payload,
		MaxAttempts: e.MaxAttempts,
	})
	if err != nil {
		return dbErrors.Map(err)
	}

	return nil
}

// CreateMany inserts pending events in one statement.
func (r *Repository) CreateMany(ctx context.Context, events []*NewEvent) error {
	if len(events) == 0 {
		return nil
	}
	if len(events) > maxCreateManyItems {
		return ErrCreateManyItemsTooLarge
	}

	params := make([]db.OutboxEventCreateManyParams, len(events))
	for i, e := range events {
		params[i] = db.OutboxEventCreateManyParams{
			Type:        e.Type,
			TraceID:     e.TraceID,
			Payload:     e.Payload,
			MaxAttempts: e.MaxAttempts,
		}
	}

	if _, err := r.store.OutboxEventCreateMany(ctx, params); err != nil {
		return dbErrors.Map(err)
	}

	return nil
}

// ClaimPending leases up to limit due events of the given types and increments
// their attempts. It may return fewer than limit.
func (r *Repository) ClaimPending(
	ctx context.Context,
	workerID uuid.UUID,
	leaseDuration time.Duration,
	types []string,
	limit int32,
) ([]*Event, error) {
	if leaseDuration <= 0 {
		return nil, ErrLeaseDurationInvalid
	}
	if limit > maxClaimLimit {
		return nil, ErrClaimPendingLimitTooLarge
	}
	if limit <= 0 || len(types) == 0 {
		return nil, nil
	}

	rows, err := r.store.OutboxEventClaimPending(ctx, db.OutboxEventClaimPendingParams{
		WorkerID:     workerID,
		LeaseSeconds: leaseDuration.Seconds(),
		Types:        types,
		LimitVal:     limit,
	})
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return eventsFromRows(rows), nil
}

// RenewLease extends a held lease by leaseDuration. It returns ErrLeaseLost if
// the lease expired or another worker or attempt owns the event.
func (r *Repository) RenewLease(ctx context.Context, l Lease, leaseDuration time.Duration) error {
	n, err := r.store.OutboxEventRenewLease(ctx, db.OutboxEventRenewLeaseParams{
		ID:           l.EventID,
		WorkerID:     l.WorkerID,
		Attempt:      l.Attempt,
		LeaseSeconds: leaseDuration.Seconds(),
	})
	if err != nil {
		return dbErrors.Map(err)
	}

	if n == 0 {
		return ErrLeaseLost
	}

	return nil
}

// ReleaseMany hands back leases for events that were claimed but never started
// and restores their attempts. It returns how many were released; leases
// already lost are skipped. All leases must belong to one worker.
func (r *Repository) ReleaseMany(ctx context.Context, leases []Lease) (int64, error) {
	if len(leases) == 0 {
		return 0, nil
	}
	if len(leases) > int(maxClaimLimit) {
		return 0, ErrReleaseManyTooLarge
	}

	workerID := leases[0].WorkerID
	ids := make([]uuid.UUID, len(leases))
	attempts := make([]int32, len(leases))
	for i, l := range leases {
		if l.WorkerID != workerID {
			return 0, ErrLeaseWorkerMismatch
		}
		ids[i] = l.EventID
		attempts[i] = l.Attempt
	}

	n, err := r.store.OutboxEventReleaseMany(ctx, db.OutboxEventReleaseManyParams{
		WorkerID: workerID,
		Ids:      ids,
		Attempts: attempts,
	})
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return n, nil
}

// MarkProcessed marks the leased event processed and returns its end-to-end
// latency. It returns ErrLeaseLost if the lease was lost.
func (r *Repository) MarkProcessed(ctx context.Context, l Lease) (time.Duration, error) {
	latencySeconds, err := r.store.OutboxEventMarkProcessed(ctx, db.OutboxEventMarkProcessedParams{
		ID:       l.EventID,
		WorkerID: l.WorkerID,
		Attempt:  l.Attempt,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrLeaseLost
	}
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return time.Duration(latencySeconds * float64(time.Second)), nil
}

// MarkFailed records a failed attempt and releases the lease. The event is retried
// after f.RetryDelay, or dead lettered if f.Permanent is set or attempts are
// exhausted; the result reports which. It returns ErrLeaseLost if the lease
// was lost.
func (r *Repository) MarkFailed(ctx context.Context, l Lease, f Failure) (bool, error) {
	deadLettered, err := r.store.OutboxEventMarkFailed(ctx, db.OutboxEventMarkFailedParams{
		ID:                l.EventID,
		WorkerID:          l.WorkerID,
		Attempt:           l.Attempt,
		RetryDelaySeconds: f.RetryDelay.Seconds(),
		LastError:         formatLastError(f.Err),
		Permanent:         f.Permanent,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrLeaseLost
	}
	if err != nil {
		return false, dbErrors.Map(err)
	}

	return deadLettered, nil
}

// DeadLetterExhausted dead letters up to limit events that used their final
// attempt and whose lease expired without being finalized. A result equal to
// limit means more may remain.
func (r *Repository) DeadLetterExhausted(ctx context.Context, limit int32) ([]ExhaustedEvent, error) {
	if limit > maxClaimLimit {
		return nil, ErrDeadLetterLimitTooLarge
	}
	if limit <= 0 {
		return nil, nil
	}

	rows, err := r.store.OutboxEventDeadLetterExhausted(ctx, limit)
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	out := make([]ExhaustedEvent, len(rows))
	for i, row := range rows {
		out[i] = ExhaustedEvent{
			ID:          row.ID,
			Type:        row.Type,
			TraceID:     row.TraceID,
			Attempts:    row.Attempts,
			MaxAttempts: row.MaxAttempts,
			LastError:   util.FromPtr(row.LastError),
			Age:         time.Duration(row.AgeSeconds * float64(time.Second)),
		}
	}

	return out, nil
}

// DeleteProcessed deletes up to limit processed events older than retention.
// It returns how many were deleted..
func (r *Repository) DeleteProcessed(ctx context.Context, retention time.Duration, limit int32) (int64, error) {
	if retention <= 0 {
		return 0, ErrRetentionInvalid
	}
	if limit > maxClaimLimit {
		return 0, ErrDeleteLimitTooLarge
	}
	if limit <= 0 {
		return 0, nil
	}

	n, err := r.store.OutboxEventDeleteProcessed(ctx, db.OutboxEventDeleteProcessedParams{
		RetentionSeconds: retention.Seconds(),
		LimitVal:         limit,
	})
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return n, nil
}

// DeleteDeadLettered deletes up to limit dead lettered events older than
// retention, measured from dead_lettered_at. It returns how many were deleted.
func (r *Repository) DeleteDeadLettered(ctx context.Context, retention time.Duration, limit int32) (int64, error) {
	if retention <= 0 {
		return 0, ErrRetentionInvalid
	}
	if limit > maxClaimLimit {
		return 0, ErrDeleteLimitTooLarge
	}
	if limit <= 0 {
		return 0, nil
	}

	n, err := r.store.OutboxEventDeleteDeadLettered(ctx, db.OutboxEventDeleteDeadLetteredParams{
		RetentionSeconds: retention.Seconds(),
		LimitVal:         limit,
	})
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return n, nil
}

// OldestDue returns the type and overdue duration of the most overdue claimable
// event. It returns an empty type and zero when nothing is due.
func (r *Repository) OldestDue(ctx context.Context) (string, time.Duration, error) {
	row, err := r.store.OutboxEventOldestDue(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, dbErrors.Map(err)
	}

	return row.Type, time.Duration(row.LagSeconds * float64(time.Second)), nil
}

func eventFromRow(row db.OutboxEvent) *Event {
	return &Event{
		ID:             row.ID,
		Type:           row.Type,
		TraceID:        row.TraceID,
		Payload:        row.Payload,
		ProcessedAt:    row.ProcessedAt,
		DeadLetteredAt: row.DeadLetteredAt,
		Attempts:       row.Attempts,
		MaxAttempts:    row.MaxAttempts,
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
