package outbox

import (
	"context"
	"time"

	"bonfire-api/internal/db"

	"github.com/google/uuid"
)

var dbErrors = db.ErrorMapper{
	NotFound: ErrNotFound,
}

type Repository struct {
	store *db.Store
}

func NewRepository(store *db.Store) *Repository {
	return &Repository{store: store}
}

// Create inserts one pending event. Call it with the transaction context from
// ExecTx so the event commits or rolls back with the domain write; using the
// outer context would commit it independently.
func (r *Repository) Create(ctx context.Context, e *Event) error {
	err := r.store.OutboxEventCreate(ctx, db.OutboxEventCreateParams{
		ID:          e.ID,
		Type:        e.Type,
		TraceID:     e.TraceID,
		Payload:     e.Payload,
		MaxAttempts: int32(e.MaxAttempts),
	})
	if err != nil {
		return dbErrors.Map(err)
	}

	return nil
}

// CreateBatch inserts several pending events in one COPY round trip, with the
// same transactional requirement as Create. The batch is all-or-nothing, and an
// empty slice is a no-op.
func (r *Repository) CreateBatch(ctx context.Context, events []*Event) error {
	if len(events) == 0 {
		return nil
	}

	params := make([]db.OutboxEventCreateBatchParams, len(events))
	for i, e := range events {
		params[i] = db.OutboxEventCreateBatchParams{
			ID:          e.ID,
			Type:        e.Type,
			TraceID:     e.TraceID,
			Payload:     e.Payload,
			MaxAttempts: int32(e.MaxAttempts),
		}
	}

	if _, err := r.store.OutboxEventCreateBatch(ctx, params); err != nil {
		return dbErrors.Map(err)
	}

	return nil
}

// DeadLetterExhausted dead-letters up to limit due events at or past
// max_attempts whose lease expired without finalization (unclaimable by
// ClaimPending). Clears lock ownership to fence late finalizers with
// ErrLeaseLost; concurrent sweeps split work via SKIP LOCKED. Returning limit
// rows means more may remain.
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
			// last_error is nullable in the schema; deref maps nil to "" for logging.
			LastError: deref(row.LastError),
			// age_seconds is float8 from SQL; convert to a Duration for callers.
			Age: time.Duration(row.AgeSeconds * float64(time.Second)),
		}
	}

	return out, nil
}

// ClaimPending leases up to limit due events of the given types for
// leaseDuration, returning them with incremented attempts as the lease fencing
// token. Run outside a transaction so lease timestamps reflect statement start;
// fewer than limit rows may return under contention or expired-lease reclaim.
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

// MarkProcessed records a successful handler run for the leased attempt and
// returns the event's end-to-end latency (database clock, created_at to
// processed_at). It returns ErrLeaseLost if the lease was lost to expiry,
// reclaim or the sweeper, in which case another run may own the event.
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

// Fail records a failed attempt for the leased event and releases the lease. The
// event is rescheduled after f.RetryDelay, or dead-lettered when f.Permanent is
// set or attempts are exhausted, and the result reports which. f.Err is
// sanitized and truncated to fit the last_error constraint. It returns
// ErrLeaseLost if the lease was lost.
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

// RenewLease extends a held lease by leaseDuration from the database clock. It
// returns ErrLeaseLost if the lease already expired or another worker or attempt
// owns the event, so the heartbeat can cancel the handler.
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

// ReleaseLeaseBatch hands back leases for events that were claimed but never
// started, restoring one attempt each so the aborted claim does not burn a
// retry. Each row is fenced by id, locked_by and attempt, so a lease that was
// already lost and reclaimed is skipped. It returns how many leases were
// released; fewer than len(leases) is harmless. All leases must belong to workerID.
func (r *Repository) ReleaseLeaseBatch(ctx context.Context, workerID uuid.UUID, leases []Lease) (int64, error) {
	if len(leases) == 0 {
		return 0, nil
	}

	ids := make([]uuid.UUID, len(leases))
	attempts := make([]int32, len(leases))
	for i, l := range leases {
		ids[i] = l.EventID
		attempts[i] = int32(l.Attempt)
	}

	n, err := r.store.OutboxEventReleaseLeaseBatch(ctx, db.OutboxEventReleaseLeaseBatchParams{
		WorkerID: workerID,
		Ids:      ids,
		Attempts: attempts,
	})
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return n, nil
}

// DeleteProcessedBatch deletes up to limit processed events older than
// retention and returns how many it removed. A result equal to limit means more
// may remain, so the janitor calls it again.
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

// DeleteDeadLetteredBatch deletes up to limit dead-lettered events older than
// retention, measured from dead_lettered_at, and returns how many it removed.
// Dead letters are the only record of permanently failed events, so keep
// retention long enough to inspect and requeue them.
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

// OldestDueAge returns how long the oldest claimable event has been overdue, or
// zero when nothing is due. Events whose lease expired count as overdue, and
// events of types no running worker handles are included on purpose, so a large
// value means workers are stuck, down, or missing a handler.
func (r *Repository) OldestDueAge(ctx context.Context) (time.Duration, error) {
	secs, err := r.store.OutboxEventOldestDueLag(ctx)
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return time.Duration(secs * float64(time.Second)), nil
}

// ListDeadLettered returns up to limit dead-lettered events, newest first,
// optionally restricted to eventType (empty means all types).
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

// CountDeadLettered returns the number of dead-lettered events, optionally
// restricted to eventType (empty means all types).
func (r *Repository) CountDeadLettered(ctx context.Context, eventType string) (int64, error) {
	n, err := r.store.OutboxEventCountDeadLettered(ctx, optionalString(eventType))
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return n, nil
}

// RequeueDeadLetter makes one dead-lettered event due again with attempts reset
// to zero, keeping its last_error for history. It returns ErrNotFound if the
// event does not exist or is not dead-lettered. The handler may repeat a side
// effect that already happened, so rely on the event ID as an idempotency key.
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

// RequeueDeadLetteredByType requeues every dead-lettered event of eventType and
// returns how many it requeued, or ErrEventTypeRequired for an empty type. The
// update is unbounded and all rows become due at once, so a large set can
// produce a burst of work and side effects.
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
