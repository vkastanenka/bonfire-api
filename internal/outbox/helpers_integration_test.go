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

type env struct {
	pool  *pgxpool.Pool
	store *db.Store
	repo  *Repository
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := pg.NewDB(t)
	store := db.NewStore(pool)
	return &env{pool: pool, store: store, repo: NewRepository(store)}
}

func mustNew(t *testing.T) *NewEvent {
	t.Helper()
	ev, err := New(testType, map[string]int{"k": 1})
	require.NoError(t, err)
	return ev
}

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

func (e *env) count(t *testing.T) int {
	t.Helper()
	var n int
	err := e.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM outbox_events`).Scan(&n)
	require.NoError(t, err)
	return n
}

type row struct {
	Attempts       int32
	LockedBy       *uuid.UUID
	ProcessedAt    *time.Time
	DeadLetteredAt *time.Time
	LastError      *string
}

func (e *env) fetch(id uuid.UUID) (row, error) {
	var r row
	err := e.pool.QueryRow(context.Background(),
		`SELECT attempts, locked_by, processed_at, dead_lettered_at, last_error
		 FROM outbox_events WHERE id = $1`, id).
		Scan(&r.Attempts, &r.LockedBy, &r.ProcessedAt, &r.DeadLetteredAt, &r.LastError)
	return r, err
}

func (e *env) get(t *testing.T, id uuid.UUID) row {
	t.Helper()
	r, err := e.fetch(id)
	require.NoError(t, err)
	return r
}

func (e *env) claim(t *testing.T, worker uuid.UUID, limit int32) []*Event {
	t.Helper()
	evs, err := e.repo.ClaimPending(context.Background(), worker, testLease, []string{testType}, limit)
	require.NoError(t, err)
	return evs
}

func (e *env) claimOne(t *testing.T, worker uuid.UUID) *Event {
	t.Helper()
	evs := e.claim(t, worker, 1)
	require.Len(t, evs, 1)
	return evs[0]
}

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

func leaseFor(ev *Event, worker uuid.UUID) Lease {
	return Lease{EventID: ev.ID, WorkerID: worker, Attempt: ev.Attempts}
}

func rawPayload(s string) json.RawMessage { return json.RawMessage(s) }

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

func startWorker(t *testing.T, w *Worker) {
	t.Helper()
	startWorkerCtx(context.Background(), t, w)
}

func startWorkerCtx(ctx context.Context, t *testing.T, w *Worker) {
	t.Helper()
	w.Start(ctx)
	t.Cleanup(func() { stopWorker(t, w) })
}

func stopWorker(t *testing.T, w *Worker) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), w.DrainTimeout())
	defer cancel()
	w.Stop(ctx)
}

func waitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func (e *env) countWhere(where string) int {
	var n int
	err := e.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM outbox_events WHERE `+where).Scan(&n)
	if err != nil {
		return -1
	}
	return n
}

func (e *env) waitFor(t *testing.T, id uuid.UUID, cond func(row) bool) row {
	t.Helper()
	require.Eventually(t, func() bool {
		r, err := e.fetch(id)
		return err == nil && cond(r)
	}, 10*time.Second, 20*time.Millisecond)
	return e.get(t, id)
}

func isProcessed(r row) bool    { return r.ProcessedAt != nil }
func isDeadLettered(r row) bool { return r.DeadLetteredAt != nil }

func (e *env) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	_, err := e.pool.Exec(context.Background(), sql, args...)
	require.NoError(t, err)
}

func (e *env) exists(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	var n int
	err := e.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM outbox_events WHERE id = $1`, id).Scan(&n)
	require.NoError(t, err)
	return n == 1
}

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

func (e *env) seedFinishedBulk(t *testing.T, column string, age time.Duration, n int) {
	t.Helper()
	e.exec(t,
		`INSERT INTO outbox_events (max_attempts, attempts, type, payload, `+column+`)
		 SELECT 5, 1, $1::text, '{"k":1}'::jsonb, now() - make_interval(secs => $2::float8)
		 FROM generate_series(1, $3::int)`,
		testType, age.Seconds(), n)
}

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

func (e *env) backdateCreated(t *testing.T, id uuid.UUID, age time.Duration) {
	t.Helper()
	e.exec(t, `UPDATE outbox_events
	           SET created_at = now() - make_interval(secs => $2::float8)
	           WHERE id = $1`, id, age.Seconds())
}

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

func startJanitor(t *testing.T, j *Janitor) {
	t.Helper()
	j.Start(context.Background())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		j.Stop(ctx)
	})
}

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

func captureLogs(t *testing.T) *logCapture {
	t.Helper()
	c := &logCapture{}
	prev := slog.Default()
	slog.SetDefault(slog.New(c))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return c
}
