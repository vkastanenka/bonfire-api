//go:build integration

package outbox

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"
	"time"

	"bonfire-api/internal/db"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

const (
	testType  = "test.event"
	testLease = time.Minute
)

// ---------------------------------------------------------------------------
// Test Environment & Database Inspection
// ---------------------------------------------------------------------------

// env bundles the Postgres pool, SQLC/db store, and outbox repository for a
// single integration test.
type env struct {
	pool  *pgxpool.Pool
	store *db.Store
	repo  *Repository
}

// row captures the mutable lifecycle columns of an outbox_events record used
// for test assertions.
type row struct {
	Attempts       int32
	LockedBy       *uuid.UUID
	ProcessedAt    *time.Time
	DeadLetteredAt *time.Time
	LastError      *string
}

// newEnv provisions an isolated database connection and repository for a test.
func newEnv(t *testing.T) *env {
	t.Helper()

	// Create a test-scoped pool and wire the repository over the db store.
	pool := pg.NewDB(t)
	store := db.NewStore(pool)
	return &env{
		pool:  pool,
		store: store,
		repo:  NewRepository(store),
	}
}

// exec runs a SQL statement against outbox_events and fails on error.
func (e *env) exec(t *testing.T, sql string, args ...any) {
	t.Helper()

	_, err := e.pool.Exec(context.Background(), sql, args...)
	require.NoError(t, err)
}

// count returns the total number of rows currently in outbox_events.
func (e *env) count(t *testing.T) int {
	t.Helper()

	var n int
	err := e.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM outbox_events`).Scan(&n)
	require.NoError(t, err)
	return n
}

// countWhere returns the number of outbox_events matching a raw SQL predicate,
// or -1 if the query fails.
func (e *env) countWhere(where string) int {
	var n int
	err := e.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM outbox_events WHERE `+where).Scan(&n)
	if err != nil {
		return -1
	}
	return n
}

// exists reports whether an outbox event with id is currently present.
func (e *env) exists(t *testing.T, id uuid.UUID) bool {
	t.Helper()

	var n int
	err := e.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM outbox_events WHERE id = $1`, id).Scan(&n)
	require.NoError(t, err)
	return n == 1
}

// fetch reads the lifecycle state of an event without failing the test,
// making it safe for polling loops.
func (e *env) fetch(id uuid.UUID) (row, error) {
	var r row
	err := e.pool.QueryRow(context.Background(),
		`SELECT attempts, locked_by, processed_at, dead_lettered_at, last_error
		 FROM outbox_events WHERE id = $1`, id).
		Scan(&r.Attempts, &r.LockedBy, &r.ProcessedAt, &r.DeadLetteredAt, &r.LastError)
	return r, err
}

// get fetches the lifecycle state of an event and requires the query to succeed.
func (e *env) get(t *testing.T, id uuid.UUID) row {
	t.Helper()

	r, err := e.fetch(id)
	require.NoError(t, err)
	return r
}

// ---------------------------------------------------------------------------
// Event Fixtures & Lease Helpers
// ---------------------------------------------------------------------------

// mustNew constructs a sample NewEvent with the default test payload.
func mustNew(t *testing.T) *NewEvent {
	t.Helper()

	ev, err := New(testType, map[string]int{"k": 1})
	require.NoError(t, err)
	return ev
}

// rawPayload converts a JSON literal string into a json.RawMessage.
func rawPayload(s string) json.RawMessage { return json.RawMessage(s) }

// leaseFor builds a Lease token matching the given event and worker attempt.
func leaseFor(ev *Event, worker uuid.UUID) Lease {
	return Lease{
		EventID:  ev.ID,
		WorkerID: worker,
		Attempt:  ev.Attempts,
	}
}

// seed inserts a pending test event with the given max_attempts budget.
func (e *env) seed(t *testing.T, maxAttempts int32) uuid.UUID {
	t.Helper()

	var id uuid.UUID
	err := e.pool.QueryRow(context.Background(),
		`INSERT INTO outbox_events (max_attempts, type, payload)
		 VALUES ($1, $2, '{"k":1}') RETURNING id`,
		maxAttempts, testType).Scan(&id)
	require.NoError(t, err)
	return id
}

// seedDue inserts an event whose next_attempt_at is already overdue by age.
func (e *env) seedDue(t *testing.T, typ string, overdue time.Duration) uuid.UUID {
	t.Helper()

	var id uuid.UUID
	err := e.pool.QueryRow(context.Background(),
		`INSERT INTO outbox_events (max_attempts, type, payload, next_attempt_at)
		 VALUES (5, $1, '{"k":1}', now() - make_interval(secs => $2::float8))
		 RETURNING id`, typ, overdue.Seconds()).Scan(&id)
	require.NoError(t, err)
	return id
}

// seedFinished inserts a single completed or dead-lettered event aged by age
// in the specified timestamp column.
func (e *env) seedFinished(t *testing.T, column string, age time.Duration) uuid.UUID {
	t.Helper()

	var id uuid.UUID
	err := e.pool.QueryRow(context.Background(),
		`INSERT INTO outbox_events (max_attempts, attempts, type, payload, `+column+`)
		 VALUES (5, 1, $1, '{"k":1}', now() - make_interval(secs => $2::float8))
		 RETURNING id`, testType, age.Seconds()).Scan(&id)
	require.NoError(t, err)
	return id
}

// seedFinishedBulk inserts n aged finished events for retention/batch tests.
func (e *env) seedFinishedBulk(t *testing.T, column string, age time.Duration, n int) {
	t.Helper()

	e.exec(t,
		`INSERT INTO outbox_events (max_attempts, attempts, type, payload, `+column+`)
		 SELECT 5, 1, $1::text, '{"k":1}'::jsonb, now() - make_interval(secs => $2::float8)
		 FROM generate_series(1, $3::int)`,
		testType, age.Seconds(), n)
}

// backdateCreated shifts created_at backward by age for age-based assertions.
func (e *env) backdateCreated(t *testing.T, id uuid.UUID, age time.Duration) {
	t.Helper()

	e.exec(t, `UPDATE outbox_events
	           SET created_at = now() - make_interval(secs => $2::float8)
	           WHERE id = $1`, id, age.Seconds())
}

// expireLease forces an active lease and its next retry timestamp into the past
// so recovery/reclaim logic can pick it up immediately.
func (e *env) expireLease(t *testing.T, id uuid.UUID) {
	t.Helper()

	tag, err := e.pool.Exec(context.Background(),
		`UPDATE outbox_events
		 SET next_attempt_at = now() - interval '1 second',
		     lease_expires_at = now() - interval '1 second'
		 WHERE id = $1 AND locked_by IS NOT NULL`, id)
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected())
}

// ---------------------------------------------------------------------------
// Repository Claim Helpers
// ---------------------------------------------------------------------------

// claim leases up to limit pending test events for worker.
func (e *env) claim(t *testing.T, worker uuid.UUID, limit int32) []*Event {
	t.Helper()

	evs, err := e.repo.ClaimPending(context.Background(), worker, testLease, []string{testType}, limit)
	require.NoError(t, err)
	return evs
}

// claimOne leases exactly one pending test event for worker.
func (e *env) claimOne(t *testing.T, worker uuid.UUID) *Event {
	t.Helper()

	evs := e.claim(t, worker, 1)
	require.Len(t, evs, 1)
	return evs[0]
}

// ---------------------------------------------------------------------------
// Predicates & Async Synchronization
// ---------------------------------------------------------------------------

func isProcessed(r row) bool    { return r.ProcessedAt != nil }
func isDeadLettered(r row) bool { return r.DeadLetteredAt != nil }

// waitFor polls an event row until cond returns true or the test timeout expires.
func (e *env) waitFor(t *testing.T, id uuid.UUID, cond func(row) bool) row {
	t.Helper()

	// Poll fetch rather than get so transient DB/read hiccups retry within Eventually.
	require.Eventually(t, func() bool {
		r, err := e.fetch(id)
		return err == nil && cond(r)
	}, 10*time.Second, 20*time.Millisecond)
	return e.get(t, id)
}

// waitSignal blocks until ch closes/emits or fails after a 10s guard timeout.
func waitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()

	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// ---------------------------------------------------------------------------
// Worker & Janitor Lifecycle Helpers
// ---------------------------------------------------------------------------

// newWorker constructs a Worker with fast polling/sweep defaults and optional
// config overrides.
func (e *env) newWorker(t *testing.T, tweaks ...func(*Config)) *Worker {
	t.Helper()

	cfg := Config{
		PollInterval:  20 * time.Millisecond,
		SweepInterval: 50 * time.Millisecond,
		backoff:       func(int) time.Duration { return 0 },
	}
	for _, tweak := range tweaks {
		tweak(&cfg)
	}

	w, err := NewWorker(e.repo, cfg)
	require.NoError(t, err)
	return w
}

// startWorker starts w with a background context and registers cleanup shutdown.
func startWorker(t *testing.T, w *Worker) {
	t.Helper()
	startWorkerCtx(context.Background(), t, w)
}

// startWorkerCtx starts w with ctx and guarantees drain/stop on test cleanup.
func startWorkerCtx(ctx context.Context, t *testing.T, w *Worker) {
	t.Helper()

	w.Start(ctx)
	t.Cleanup(func() { stopWorker(t, w) })
}

// stopWorker drains and stops w within its configured DrainTimeout.
func stopWorker(t *testing.T, w *Worker) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), w.DrainTimeout())
	defer cancel()
	w.Stop(ctx)
}

// newJanitor constructs a Janitor with short intervals.
func (e *env) newJanitor(t *testing.T, tweaks ...func(*JanitorConfig)) *Janitor {
	t.Helper()

	cfg := JanitorConfig{
		Interval:            20 * time.Millisecond,
		ProcessedRetention:  time.Hour,
		DeadLetterRetention: time.Hour,
	}
	for _, tweak := range tweaks {
		tweak(&cfg)
	}

	j, err := NewJanitor(e.repo, cfg)
	require.NoError(t, err)
	return j
}

// startJanitor starts j and registers a bounded shutdown in t.Cleanup.
func startJanitor(t *testing.T, j *Janitor) {
	t.Helper()

	j.Start(context.Background())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		j.Stop(ctx)
	})
}

// ---------------------------------------------------------------------------
// Structured Log Capture
// ---------------------------------------------------------------------------

// logCapture is a thread-safe slog.Handler that records emitted log records
// for assertions.
type logCapture struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }
func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler       { return c }
func (c *logCapture) WithGroup(string) slog.Handler            { return c }

func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recs = append(c.recs, r.Clone())
	return nil
}

// find returns all captured records matching msg.
func (c *logCapture) find(msg string) []slog.Record {
	c.mu.Lock()
	defer c.mu.Unlock()

	var out []slog.Record
	for _, r := range c.recs {
		if r.Message == msg {
			out = append(out, r)
		}
	}
	return out
}

// attrValue looks up the string representation of a top-level slog attribute.
func attrValue(r slog.Record, key string) (string, bool) {
	var (
		val   string
		found bool
	)
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			val, found = a.Value.String(), true
			return false
		}
		return true
	})
	return val, found
}

// captureLogs swaps the default slog logger for the duration of t and returns
// the recorder.
func captureLogs(t *testing.T) *logCapture {
	t.Helper()

	c := &logCapture{}
	prev := slog.Default()
	slog.SetDefault(slog.New(c))
	// Restore the previous default logger before t finishes.
	t.Cleanup(func() { slog.SetDefault(prev) })
	return c
}
