//go:build integration

package outbox

import (
	"context"
	"encoding/json"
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

func (e *env) get(t *testing.T, id uuid.UUID) row {
	t.Helper()
	var r row
	err := e.pool.QueryRow(context.Background(),
		`SELECT attempts, locked_by, processed_at, dead_lettered_at, last_error
		 FROM outbox_events WHERE id = $1`, id).
		Scan(&r.Attempts, &r.LockedBy, &r.ProcessedAt, &r.DeadLetteredAt, &r.LastError)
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
