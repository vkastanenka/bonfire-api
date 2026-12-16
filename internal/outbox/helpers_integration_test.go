//go:build integration

package outbox_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"bonfire-api/internal/db"
	"bonfire-api/internal/outbox"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/goleak"
)

const (
	testType        = "test.event"
	seedMaxAttempts = 3
)

// noLeaks fails the test if goroutines started during it are still running at
// the end. Call it first in the test so it runs last (cleanups are LIFO), after
// the pool is closed. Never use it in t.Parallel tests: goroutines of sibling
// tests would be reported as leaks.
func noLeaks(t testing.TB) {
	t.Helper()
	t.Cleanup(func() { goleak.VerifyNone(t, leakBaseline) })
}

// newRepo returns a Repository on a fresh private database.
func newRepo(t testing.TB) (*outbox.Repository, *db.Store, *pgxpool.Pool) {
	t.Helper()
	pool := pg.NewDB(t)
	store := db.NewStore(pool)
	return outbox.NewRepository(store), store, pool
}

// state is a row lifecycle state. The L2 matrix runs every operation against
// every state.
type state int

const (
	statePending       state = iota // due now, never claimed
	stateBackoff                    // failed once, retry scheduled in the future, no lease
	stateLeasedLive                 // claimed, lease not expired, attempts < max
	stateLeasedExpired              // claimed, lease expired, attempts < max
	stateFinalLive                  // claimed on the final attempt, lease live
	stateFinalExpired               // claimed on the final attempt, lease expired
	stateProcessed
	stateDeadLettered
)

var allStates = []state{
	statePending, stateBackoff, stateLeasedLive, stateLeasedExpired,
	stateFinalLive, stateFinalExpired, stateProcessed, stateDeadLettered,
}

func (s state) String() string {
	return [...]string{
		"pending", "backoff", "leased-live", "leased-expired",
		"final-live", "final-expired", "processed", "dead-lettered",
	}[s]
}

// seeded describes an inserted row. Worker is the lease owner for locked states
// and otherwise the would-be owner, and Attempt is the row's attempts value, so
// lease() is always the token the matrix passes to operations.
type seeded struct {
	ID          uuid.UUID
	Type        string
	Worker      uuid.UUID
	Attempt     int32
	MaxAttempts int32
}

func (s seeded) lease() outbox.Lease {
	return outbox.Lease{EventID: s.ID, WorkerID: s.Worker, Attempt: s.Attempt}
}

type seedSpec struct {
	attempts                           int32
	locked                             bool
	next, lease, processed, dead, lerr string // SQL expressions
}

func specFor(st state) seedSpec {
	const (
		past   = "now() - interval '1 minute'"
		future = "now() + interval '1 hour'"
	)
	switch st {
	case statePending:
		return seedSpec{attempts: 0, next: "now() - interval '1 second'", lease: "NULL", processed: "NULL", dead: "NULL", lerr: "NULL"}
	case stateBackoff:
		return seedSpec{attempts: 1, next: future, lease: "NULL", processed: "NULL", dead: "NULL", lerr: "'boom'"}
	case stateLeasedLive:
		return seedSpec{attempts: 1, locked: true, next: future, lease: future, processed: "NULL", dead: "NULL", lerr: "NULL"}
	case stateLeasedExpired:
		return seedSpec{attempts: 1, locked: true, next: past, lease: past, processed: "NULL", dead: "NULL", lerr: "NULL"}
	case stateFinalLive:
		return seedSpec{attempts: seedMaxAttempts, locked: true, next: future, lease: future, processed: "NULL", dead: "NULL", lerr: "NULL"}
	case stateFinalExpired:
		return seedSpec{attempts: seedMaxAttempts, locked: true, next: past, lease: past, processed: "NULL", dead: "NULL", lerr: "NULL"}
	case stateProcessed:
		return seedSpec{attempts: 1, next: past, lease: "NULL", processed: past, dead: "NULL", lerr: "NULL"}
	case stateDeadLettered:
		return seedSpec{attempts: 1, next: past, lease: "NULL", processed: "NULL", dead: past, lerr: "'permanent'"}
	}
	panic(fmt.Sprintf("unknown state %d", st))
}

// seed inserts a row in st with the default event type.
func seed(t testing.TB, pool *pgxpool.Pool, st state) seeded {
	t.Helper()
	return seedType(t, pool, st, testType)
}

// seedType inserts a row in st with the given event type. Timestamps come from
// the database clock, matching production, and every row is created an hour ago
// so latency values are plausible.
func seedType(t testing.TB, pool *pgxpool.Pool, st state, eventType string) seeded {
	t.Helper()

	sp := specFor(st)
	s := seeded{
		ID:          uuid.Must(uuid.NewV7()),
		Type:        eventType,
		Worker:      uuid.New(),
		Attempt:     sp.attempts,
		MaxAttempts: seedMaxAttempts,
	}

	var lockedBy any
	if sp.locked {
		lockedBy = s.Worker
	}

	// The SQL fragments are fixed constants from specFor, never user input.
	q := fmt.Sprintf(`
INSERT INTO outbox_events
    (id, type, payload, max_attempts, attempts, locked_by, created_at, updated_at,
     next_attempt_at, lease_expires_at, processed_at, dead_lettered_at, last_error)
VALUES
    ($1::uuid, $2::text, '{"k":"v"}'::jsonb, $3::int, $4::int, $5::uuid,
     now() - interval '1 hour', now() - interval '1 hour',
     %s, %s, %s, %s, %s)`,
		sp.next, sp.lease, sp.processed, sp.dead, sp.lerr)

	if _, err := pool.Exec(context.Background(), q,
		s.ID, s.Type, s.MaxAttempts, sp.attempts, lockedBy); err != nil {
		t.Fatalf("seed %s: %v", st, err)
	}

	return s
}

// row is a raw view of outbox_events, independent of generated types so helpers
// keep working if sqlc naming changes.
type row struct {
	ID             uuid.UUID
	LockedBy       *uuid.UUID
	CreatedAt      time.Time
	UpdatedAt      time.Time
	NextAttemptAt  time.Time
	LeaseExpiresAt *time.Time
	ProcessedAt    *time.Time
	DeadLetteredAt *time.Time
	Attempts       int32
	MaxAttempts    int32
	Type           string
	LastError      *string
}

// getRow reads one row and fails the test if it does not exist.
func getRow(t testing.TB, pool *pgxpool.Pool, id uuid.UUID) row {
	t.Helper()

	var r row
	err := pool.QueryRow(context.Background(), `
SELECT id, locked_by, created_at, updated_at, next_attempt_at, lease_expires_at,
       processed_at, dead_lettered_at, attempts, max_attempts, type, last_error
FROM outbox_events WHERE id = $1`, id).Scan(
		&r.ID, &r.LockedBy, &r.CreatedAt, &r.UpdatedAt, &r.NextAttemptAt, &r.LeaseExpiresAt,
		&r.ProcessedAt, &r.DeadLetteredAt, &r.Attempts, &r.MaxAttempts, &r.Type, &r.LastError)
	if err != nil {
		t.Fatalf("getRow %s: %v", id, err)
	}
	return r
}

// rowExists reports whether id is present.
func rowExists(t testing.TB, pool *pgxpool.Pool, id uuid.UUID) bool {
	t.Helper()

	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM outbox_events WHERE id = $1`, id).Scan(&n); err != nil {
		t.Fatalf("rowExists: %v", err)
	}
	return n > 0
}

// dbNow returns the database clock.
func dbNow(t testing.TB, pool *pgxpool.Pool) time.Time {
	t.Helper()

	var now time.Time
	if err := pool.QueryRow(context.Background(), `SELECT now()`).Scan(&now); err != nil {
		t.Fatalf("dbNow: %v", err)
	}
	return now
}

func mustExec(t testing.TB, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

// Time helpers. Production only ever uses the database clock, so tests move
// rows through time by rewriting their timestamps instead of sleeping.

// expireLease moves a held lease into the past. Both columns change in one
// statement because the table CHECK requires them to be equal while locked.
func expireLease(t testing.TB, pool *pgxpool.Pool, id uuid.UUID) {
	t.Helper()
	mustExec(t, pool, `
UPDATE outbox_events
SET lease_expires_at = now() - interval '1 minute',
    next_attempt_at  = now() - interval '1 minute'
WHERE id = $1`, id)
}

// makeDue makes an unlocked row claimable now.
func makeDue(t testing.TB, pool *pgxpool.Pool, id uuid.UUID) {
	t.Helper()
	mustExec(t, pool,
		`UPDATE outbox_events SET next_attempt_at = now() - interval '1 second' WHERE id = $1`, id)
}

// stealLease simulates another worker reclaiming the event: a new owner and
// attempts + 1, which is the fencing token the original holder no longer has.
// The new lease is live. The row must have an attempt left to burn.
func stealLease(t testing.TB, pool *pgxpool.Pool, id, newOwner uuid.UUID) {
	t.Helper()
	mustExec(t, pool, `
UPDATE outbox_events
SET locked_by        = $2,
    attempts         = attempts + 1,
    lease_expires_at = now() + interval '1 hour',
    next_attempt_at  = now() + interval '1 hour'
WHERE id = $1`, id, newOwner)
}
