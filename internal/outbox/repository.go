package outbox

import (
	"context"
	"errors"
	"time"

	"bonfire-api/internal/db"
	"bonfire-api/internal/errs"

	"github.com/google/uuid"
)

var (
	// ErrNotFound indicates a requested outbox event does not exist.
	ErrNotFound  = errs.NotFound("OUTBOX_EVENT_NOT_FOUND", "Outbox event not found.")
	ErrLeaseLost = errors.New("outbox: lease lost")
)

// dbErrors maps database driver errors into domain and errs errors.
var dbErrors = db.ErrorMapper{
	NotFound: ErrNotFound,
}

// Repository persists and transitions outbox events in the database.
type Repository struct {
	store *db.Store
}

// NewRepository constructs an Outbox Repository backed by store.
func NewRepository(store *db.Store) *Repository {
	return &Repository{store: store}
}

// Create inserts a single outbox event into storage.
func (r *Repository) Create(ctx context.Context, e *Event) error {
	err := r.store.OutboxEventCreate(ctx, db.OutboxEventCreateParams{
		ID:            e.ID,
		Type:          e.Type,
		Payload:       e.Payload,
		CreatedAt:     e.CreatedAt,
		UpdatedAt:     e.UpdatedAt,
		NextAttemptAt: e.NextAttemptAt,
		MaxAttempts:   int32(e.MaxAttempts),
	})
	if err != nil {
		return dbErrors.Map(err)
	}

	return nil
}

// CreateBatch inserts multiple outbox events into storage.
func (r *Repository) CreateBatch(ctx context.Context, events []*Event) error {
	if len(events) == 0 {
		return nil
	}

	params := make([]db.OutboxEventCreateBatchParams, len(events))
	for i, e := range events {
		params[i] = db.OutboxEventCreateBatchParams{
			ID:            e.ID,
			Type:          e.Type,
			Payload:       e.Payload,
			CreatedAt:     e.CreatedAt,
			UpdatedAt:     e.UpdatedAt,
			NextAttemptAt: e.NextAttemptAt,
			MaxAttempts:   int32(e.MaxAttempts),
		}
	}

	if _, err := r.store.OutboxEventCreateBatch(ctx, params); err != nil {
		return dbErrors.Map(err)
	}

	return nil
}

// DeadLetterExhausted moves unclaimed events whose attempts are exhausted and
// whose lease deadline has passed at or before now into the dead letter state.
func (r *Repository) DeadLetterExhausted(ctx context.Context, now time.Time) (int64, error) {
	n, err := r.store.OutboxEventDeadLetterExhausted(ctx, now)
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return n, nil
}

// ClaimPending leases up to limit due events to workerID. The attempt is counted here.
func (r *Repository) ClaimPending(
	ctx context.Context,
	workerID uuid.UUID,
	leaseExpiresAt, now time.Time,
	limit int,
) ([]*Event, error) {
	rows, err := r.store.OutboxEventClaimPending(ctx, db.OutboxEventClaimPendingParams{
		Now:            now,
		LimitVal:       int32(limit),
		WorkerID:       workerID,
		LeaseExpiresAt: leaseExpiresAt,
	})
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return eventsFromRows(rows), nil
}

// MarkProcessed persists completion for an event leased by workerID, or returns
// ErrLeaseLost if the lease is no longer held.
func (r *Repository) MarkProcessed(ctx context.Context, e *Event, workerID uuid.UUID) error {
	n, err := r.store.OutboxEventMarkProcessed(ctx, db.OutboxEventMarkProcessedParams{
		ID:       e.ID,
		WorkerID: workerID,
		Now:      e.UpdatedAt,
	})
	if err != nil {
		return dbErrors.Map(err)
	}

	if n == 0 {
		return ErrLeaseLost
	}

	return nil
}

// Fail persists failure state for an event leased by workerID, or returns
// ErrLeaseLost if the lease is no longer held. Expects e.MarkFailure(...) to
// have been called first; the SQL also dead-letters on exhausted attempts as a
// safety net.
func (r *Repository) Fail(ctx context.Context, e *Event, workerID uuid.UUID) error {
	n, err := r.store.OutboxEventFail(ctx, db.OutboxEventFailParams{
		ID:            e.ID,
		WorkerID:      workerID,
		NextAttemptAt: e.NextAttemptAt,
		LastError:     e.LastError,
		Permanent:     e.IsDeadLetter(),
		Now:           e.UpdatedAt,
	})
	if err != nil {
		return dbErrors.Map(err)
	}

	if n == 0 {
		return ErrLeaseLost
	}

	return nil
}

// RenewLease extends an active lease held by workerID for event id, or returns
// ErrLeaseLost if the lease is expired or no longer held.
func (r *Repository) RenewLease(
	ctx context.Context,
	id, workerID uuid.UUID,
	leaseExpiresAt, now time.Time,
) error {
	n, err := r.store.OutboxEventRenewLease(ctx, db.OutboxEventRenewLeaseParams{
		ID:             id,
		WorkerID:       workerID,
		LeaseExpiresAt: leaseExpiresAt,
		Now:            now,
	})
	if err != nil {
		return dbErrors.Map(err)
	}

	if n == 0 {
		return ErrLeaseLost
	}

	return nil
}

// ReleaseLease persists a released lease for workerID, or returns ErrLeaseLost
// if the lease is no longer held. Expects e.ReleaseLease(at) to have been
// called first.
func (r *Repository) ReleaseLease(ctx context.Context, e *Event, workerID uuid.UUID) error {
	n, err := r.store.OutboxEventReleaseLease(ctx, db.OutboxEventReleaseLeaseParams{
		ID:       e.ID,
		WorkerID: workerID,
		Now:      e.UpdatedAt,
	})
	if err != nil {
		return dbErrors.Map(err)
	}

	if n == 0 {
		return ErrLeaseLost
	}

	return nil
}

// DeleteProcessedBatch deletes up to limit processed events whose processed_at
// timestamp is before before, returning the number of deleted rows.
func (r *Repository) DeleteProcessedBatch(ctx context.Context, before time.Time, limit int) (int64, error) {
	n, err := r.store.OutboxEventDeleteProcessedBatch(ctx, db.OutboxEventDeleteProcessedBatchParams{
		Before:   before,
		LimitVal: int32(limit),
	})
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return n, nil
}

// DeleteDeadLetteredBatch deletes up to limit dead-lettered events whose
// dead_lettered_at timestamp is before before, returning the number of deleted rows.
func (r *Repository) DeleteDeadLetteredBatch(ctx context.Context, before time.Time, limit int) (int64, error) {
	n, err := r.store.OutboxEventDeleteDeadLetteredBatch(ctx, db.OutboxEventDeleteDeadLetteredBatchParams{
		Before:   before,
		LimitVal: int32(limit),
	})
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return n, nil
}

// eventFromRow converts a sqlc database row into a domain Event.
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

// eventsFromRows converts a slice of sqlc database rows into domain Events.
func eventsFromRows(rows []db.OutboxEvent) []*Event {
	events := make([]*Event, len(rows))
	for i, row := range rows {
		events[i] = eventFromRow(row)
	}
	return events
}
