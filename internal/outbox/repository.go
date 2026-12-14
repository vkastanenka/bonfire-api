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
	ErrNotFound = errs.NotFound("OUTBOX_EVENT_NOT_FOUND", "Outbox event not found.")

	// ErrLeaseLost indicates a worker no longer holds the lease on an event: it
	// expired, was reclaimed by another worker, or the event was already finalized.
	// It never crosses an API boundary, so it is a plain sentinel.
	ErrLeaseLost = errors.New("outbox: lease lost")
)

// dbErrors maps database driver errors into domain and errs errors.
var dbErrors = db.ErrorMapper{
	NotFound: ErrNotFound,
}

// Repository persists and transitions outbox events in the database.
//
// Lease-sensitive operations (claim, renew, dead-letter sweep, cleanup) are
// evaluated with the database clock so instances with skewed clocks cannot
// reclaim each other's live leases.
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

// DeadLetterExhausted dead-letters events that were claimed on their final
// attempt but never finalized (worker crash or lease expiry). It is not filtered
// by event type, since it acts on attempt exhaustion regardless of handler.
func (r *Repository) DeadLetterExhausted(ctx context.Context) (int64, error) {
	n, err := r.store.OutboxEventDeadLetterExhausted(ctx)
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return n, nil
}

// ClaimPending leases up to limit due events of the given types to workerID for
// leaseDuration. The attempt is counted here. Events of other types are left
// untouched, so mixed-version fleets never dead-letter each other's events.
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

// MarkProcessed persists completion for an event leased by workerID, or returns
// ErrLeaseLost if the lease is no longer held. Expects e.markProcessed(at) to
// have been called first.
func (r *Repository) MarkProcessed(ctx context.Context, e *Event, workerID uuid.UUID) error {
	n, err := r.store.OutboxEventMarkProcessed(ctx, db.OutboxEventMarkProcessedParams{
		ID:       e.ID,
		WorkerID: workerID,
		Now:      e.UpdatedAt,
	})
	if err != nil {
		return dbErrors.Map(err)
	}

	return leaseResult(n)
}

// Fail persists failure state for an event leased by workerID, or returns
// ErrLeaseLost if the lease is no longer held. Expects e.markFailure(...) to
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

	return leaseResult(n)
}

// RenewLease extends an active lease held by workerID for event id by
// leaseDuration from the database's current time, or returns ErrLeaseLost if the
// lease is expired or no longer held.
func (r *Repository) RenewLease(
	ctx context.Context,
	id, workerID uuid.UUID,
	leaseDuration time.Duration,
) error {
	n, err := r.store.OutboxEventRenewLease(ctx, db.OutboxEventRenewLeaseParams{
		ID:           id,
		WorkerID:     workerID,
		LeaseSeconds: leaseDuration.Seconds(),
	})
	if err != nil {
		return dbErrors.Map(err)
	}

	return leaseResult(n)
}

// ReleaseLease persists a released lease for workerID, or returns ErrLeaseLost
// if the lease is no longer held. Expects e.releaseLease(at) to have been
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

	return leaseResult(n)
}

// RequeueDeadLetter gives a dead-lettered event a fresh set of attempts, due
// immediately (admin/manual use). It returns ErrNotFound if the event does not
// exist or is not dead-lettered.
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

// DeleteProcessedBatch deletes up to limit events processed more than retention
// ago (by database time), returning the number of deleted rows. Rows locked by
// another instance's concurrent cleanup are skipped.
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

// DeleteDeadLetteredBatch deletes up to limit events dead-lettered more than
// retention ago (by database time), returning the number of deleted rows.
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

// OldestDueAge returns how long the oldest claimable event has been due, across
// all event types, or 0 when nothing is due. A growing value signals a stuck
// worker, a missing handler, or a backlog.
func (r *Repository) OldestDueAge(ctx context.Context) (time.Duration, error) {
	secs, err := r.store.OutboxEventOldestDueLag(ctx)
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return time.Duration(secs * float64(time.Second)), nil
}

// leaseResult maps a guarded UPDATE's rows-affected count to ErrLeaseLost. Zero
// rows means the locked_by guard no longer matched: the lease expired, was
// reclaimed, or the event was already finalized.
func leaseResult(rowsAffected int64) error {
	if rowsAffected == 0 {
		return ErrLeaseLost
	}

	return nil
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
