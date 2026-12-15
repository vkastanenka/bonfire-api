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
	// ErrNotFound indicates a requested outbox event does not exist.
	ErrNotFound = errs.NotFound("OUTBOX_EVENT_NOT_FOUND", "Outbox event not found.")

	// ErrLeaseLost indicates a worker no longer holds the lease on an event: it
	// expired, was reclaimed by another worker, or the event was already finalized.
	// It never crosses an API boundary, so it is a plain sentinel.
	ErrLeaseLost = errors.New("outbox: lease lost")
)

var (
	// Maximum last error length for db constraint
	maxLastErrorLen = 4096
)

// dbErrors maps database driver errors into domain and errs errors.
var dbErrors = db.ErrorMapper{
	NotFound: ErrNotFound,
}

// Lease identifies one worker's claim on one event. Attempt is the event's
// attempt count as returned by [Repository.ClaimPending]. Because every claim
// increments it, it fences out stale holders: a run whose lease lapsed cannot
// finalize or renew a newer claim, even one made by the same worker.
type Lease struct {
	EventID  uuid.UUID
	WorkerID uuid.UUID
	Attempt  int
}

// Failure describes how a failed execution is recorded by [Repository.Fail].
type Failure struct {
	// Err is stored (sanitized) as the event's last_error.
	Err error
	// Permanent dead-letters the event regardless of remaining attempts.
	Permanent bool
	// RetryDelay is how long to wait before the next attempt when the event is
	// not dead-lettered. It is applied to the database clock.
	RetryDelay time.Duration
}

// Repository persists and transitions outbox events in the database.
//
// All lease and state-transition timestamps (claim, renew, completion, failure,
// retry scheduling, dead-letter sweep, cleanup) come from the database clock,
// so instances with skewed clocks cannot reclaim each other's live leases.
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

// CreateBatch inserts multiple outbox events into storage.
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

// ExhaustedEvent identifies an event dead-lettered by
// [Repository.DeadLetterExhausted].
type ExhaustedEvent struct {
	ID       uuid.UUID
	Type     string
	Attempts int
}

// DeadLetterExhausted dead-letters events that were claimed on their final
// attempt but never finalized (worker crash, lease expiry, or a lost result
// write) and returns them. It is not filtered by event type, since it acts on
// attempt exhaustion regardless of handler.
func (r *Repository) DeadLetterExhausted(ctx context.Context) ([]ExhaustedEvent, error) {
	rows, err := r.store.OutboxEventDeadLetterExhausted(ctx)
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	out := make([]ExhaustedEvent, len(rows))
	for i, row := range rows {
		out[i] = ExhaustedEvent{ID: row.ID, Type: row.Type, Attempts: int(row.Attempts)}
	}

	return out, nil
}

// ClaimPending leases up to limit due events of the given types to workerID for
// leaseDuration. The attempt is counted here, and the returned events carry the
// incremented count (see [Lease]). Events of other types are left untouched, so
// mixed-version fleets never dead-letter each other's events.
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

// MarkProcessed completes the leased event and returns its end-to-end latency
// (database clock, creation to completion), or ErrLeaseLost if the lease is no
// longer held.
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

// Fail records a failed execution of the leased event, or returns ErrLeaseLost
// if the lease is no longer held. The database decides the outcome: the event is
// dead-lettered if f.Permanent is set or its attempts are exhausted, and
// otherwise rescheduled after f.RetryDelay. deadLettered reports which happened.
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

	// A guarded UPDATE that matched nothing returns no rows.
	if len(rows) == 0 {
		return false, ErrLeaseLost
	}

	return rows[0], nil
}

// RenewLease extends an active lease by leaseDuration from the database's
// current time, or returns ErrLeaseLost if the lease is expired or no longer
// held.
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

// ReleaseLease hands back an event that was claimed but never started, making
// it due immediately and refunding the attempt. It returns ErrLeaseLost if the
// lease is no longer held.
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
// rows means a guard no longer matched: the lease expired, was reclaimed, or the
// event was already finalized.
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

// ErrEventTypeRequired is returned by bulk operations that must be scoped to a
// single event type.
var ErrEventTypeRequired = errors.New("outbox: event type is required")

// DeadLetter summarizes a dead-lettered event for operators. The payload is
// intentionally omitted because it may contain personal data; inspect it
// directly in the database if triage truly needs it.
type DeadLetter struct {
	ID             uuid.UUID
	Type           string
	Attempts       int
	MaxAttempts    int
	LastError      *string
	DeadLetteredAt *time.Time
}

// ListDeadLettered returns up to limit dead-lettered events, newest first. An
// empty eventType matches every type.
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

// CountDeadLettered returns how many events are dead-lettered. An empty
// eventType counts every type.
func (r *Repository) CountDeadLettered(ctx context.Context, eventType string) (int64, error) {
	n, err := r.store.OutboxEventCountDeadLettered(ctx, optionalString(eventType))
	if err != nil {
		return 0, dbErrors.Map(err)
	}

	return n, nil
}

// RequeueDeadLetter gives one dead-lettered event a fresh set of attempts, due
// immediately. It returns ErrNotFound if no dead-lettered event has that ID.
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

// RequeueDeadLetteredByType gives every dead-lettered event of eventType a fresh
// set of attempts, due immediately, and returns how many were requeued. The type
// is required so a bulk requeue is always an explicit, scoped decision.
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

// formatLastError produces a value that satisfies the last_error CHECK constraint:
// non-blank, valid UTF-8, no NUL bytes, at most maxLastErrorLen characters.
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

// optionalString maps "" to nil so a SQL filter treats it as "no filter".
func optionalString(s string) *string {
	if s == "" {
		return nil
	}

	return &s
}
