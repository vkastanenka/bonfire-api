//go:build integration

package db

import (
	"context"
	"fmt"
	"net/url"
	"sync"
	"testing"
	"time"

	"bonfire-api/internal/errs"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requirePgError asserts err carries a server error with the given SQLSTATE
// and returns it, so tests prove the real server produces what the mapper expects.
func requirePgError(t testing.TB, err error, code string) *pgconn.PgError {
	t.Helper()
	require.Error(t, err)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr, "expected a server error, got: %v", err)
	require.Equal(t, code, pgErr.Code, "unexpected SQLSTATE: %s", pgErr.Message)
	return pgErr
}

// ---------------------------------------------------------------------------
// integrity violations
// ---------------------------------------------------------------------------

func TestRealErrors_IntegrityViolations(t *testing.T) {
	_, pool := newScratch(t)
	mustExec(t, pool, "INSERT INTO uniq_probe (email) VALUES ('dup@x.io')")

	tests := []struct {
		name       string
		sql        string
		code       string
		constraint string // empty when the server reports none
		column     string // checked only when set
		want       *errs.Error
	}{
		{
			name:       "unique",
			sql:        "INSERT INTO uniq_probe (email) VALUES ('dup@x.io')",
			code:       pgerrcode.UniqueViolation,
			constraint: "uniq_probe_email_key",
			want:       ErrAlreadyExists,
		},
		// Pins decision 4: without an override these are Internal.
		{
			name:       "foreign key",
			sql:        "INSERT INTO fk_child (parent_id) VALUES (999)",
			code:       pgerrcode.ForeignKeyViolation,
			constraint: "fk_child_parent_fkey",
			want:       ErrInternal,
		},
		{
			name:   "not null",
			sql:    "INSERT INTO tx_probe (val) VALUES (NULL)",
			code:   pgerrcode.NotNullViolation,
			column: "val",
			want:   ErrInternal,
		},
		{
			name:       "check",
			sql:        "INSERT INTO check_probe (qty) VALUES (0)",
			code:       pgerrcode.CheckViolation,
			constraint: "check_probe_qty_positive",
			want:       ErrInternal,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := pool.Exec(context.Background(), tt.sql)

			pgErr := requirePgError(t, err, tt.code)
			if tt.constraint != "" {
				assert.Equal(t, tt.constraint, pgErr.ConstraintName)
			}
			if tt.column != "" {
				assert.Equal(t, tt.column, pgErr.ColumnName)
			}
			requireMapped(t, ErrorMapper{}.Map(err), err, tt.want)

			// The real constraint name must drive a repository override.
			if tt.constraint != "" {
				custom := errs.FailedPrecondition("CUSTOM_OVERRIDE", "custom")
				m := ErrorMapper{Constraints: map[string]*errs.Error{tt.constraint: custom}}
				requireMapped(t, m.Map(err), err, custom)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// row-count errors
// ---------------------------------------------------------------------------

func TestRealErrors_NoRows(t *testing.T) {
	_, pool := newScratch(t)

	var id int64
	err := pool.QueryRow(context.Background(), "SELECT id FROM tx_probe WHERE id = -1").Scan(&id)

	require.ErrorIs(t, err, pgx.ErrNoRows)
	requireMapped(t, ErrorMapper{}.Map(err), err, ErrNotFound)

	custom := errs.NotFound("PROBE_NOT_FOUND", "no such probe")
	requireMapped(t, ErrorMapper{NotFound: custom}.Map(err), err, custom)
}

// Pins decision 5: ErrTooManyRows is a caller bug, so it is Internal.
func TestRealErrors_TooManyRows(t *testing.T) {
	store, _ := newScratch(t)

	rows, err := store.db.Query(context.Background(), "SELECT g FROM generate_series(1, 2) g")
	require.NoError(t, err)
	_, err = pgx.CollectExactlyOneRow(rows, pgx.RowTo[int])

	require.ErrorIs(t, err, pgx.ErrTooManyRows)
	requireMapped(t, ErrorMapper{}.Map(err), err, ErrInternal)
}

// ---------------------------------------------------------------------------
// timeouts
// ---------------------------------------------------------------------------

func TestRealErrors_StatementTimeout(t *testing.T) {
	store, _ := newScratch(t)

	start := time.Now()
	err := store.ExecTx(context.Background(), func(txCtx context.Context) error {
		if _, err := store.db.Exec(txCtx, "SET LOCAL statement_timeout = '50ms'"); err != nil {
			return err
		}
		_, err := store.db.Exec(txCtx, "SELECT pg_sleep(10)")
		return err
	})

	requirePgError(t, err, pgerrcode.QueryCanceled)
	require.ErrorIs(t, err, ErrTimeout)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestRealErrors_ContextDeadline(t *testing.T) {
	_, pool := newScratch(t)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := pool.Exec(ctx, "SELECT pg_sleep(10)")

	require.Error(t, err)
	requireMapped(t, ErrorMapper{}.Map(err), err, ErrTimeout)
	assert.Less(t, time.Since(start), 5*time.Second)
}

// ---------------------------------------------------------------------------
// connection loss
// ---------------------------------------------------------------------------

func TestRealErrors_BackendTerminatedMidQuery(t *testing.T) {
	_, pool := newScratch(t)

	bgCtx := context.Background()
	execCtx, cancel := context.WithTimeout(bgCtx, 15*time.Second)
	defer cancel()

	conn, err := pool.Acquire(bgCtx)
	require.NoError(t, err)
	defer conn.Release() // a dead connection is discarded by the pool

	var pid int32
	require.NoError(t, conn.QueryRow(bgCtx, "SELECT pg_backend_pid()").Scan(&pid))

	// conn is used only by this goroutine until it reports back.
	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(execCtx, "SELECT pg_sleep(10)")
		done <- err
	}()

	// Wait until the server is actually running the sleep, without a fixed delay.
	require.Eventually(t, func() bool {
		var n int
		err := pool.QueryRow(bgCtx,
			"SELECT count(*) FROM pg_stat_activity WHERE pid = $1 AND state = 'active' AND query LIKE '%pg_sleep%'",
			pid).Scan(&n)
		return err == nil && n == 1
	}, 5*time.Second, 10*time.Millisecond)

	mustExec(t, pool, "SELECT pg_terminate_backend("+fmt.Sprint(pid)+")")

	var queryErr error
	select {
	case queryErr = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("query did not return after its backend was terminated")
	}

	require.Error(t, queryErr)
	t.Logf("terminated backend surfaced as: %v", queryErr) // usually 57P01 admin_shutdown
	requireMapped(t, ErrorMapper{}.Map(queryErr), queryErr, ErrUnavailable)
}

// Stretch: superusers are exempt from max_connections, so exhaust a role limit instead.
func TestRealErrors_TooManyConnectionsForRole(t *testing.T) {
	_, pool := newScratch(t)
	ctx := context.Background()

	role := fmt.Sprintf("limited_%d", time.Now().UnixNano())
	const password = "limited-pw"
	mustExec(t, pool, fmt.Sprintf(
		"CREATE ROLE %s LOGIN PASSWORD '%s' CONNECTION LIMIT 1", role, password))
	// Registered before the connection cleanup below, so it runs after it (LIFO),
	// and before newPool's cleanup closes the pool.
	t.Cleanup(func() { _, _ = pool.Exec(ctx, "DROP ROLE IF EXISTS "+role) })

	u, err := url.Parse(pool.Config().ConnString())
	require.NoError(t, err)
	u.User = url.UserPassword(role, password)

	first, err := pgx.Connect(ctx, u.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.Close(ctx) })

	_, err = pgx.Connect(ctx, u.String())

	requirePgError(t, err, pgerrcode.TooManyConnections)
	requireMapped(t, ErrorMapper{}.Map(err), err, ErrUnavailable)
}

// ---------------------------------------------------------------------------
// concurrency conflicts
// ---------------------------------------------------------------------------

func TestRealErrors_Deadlock(t *testing.T) {
	store, pool := newScratch(t)
	mustExec(t, pool, "INSERT INTO tx_probe (id, val) VALUES (1, 'a'), (2, 'b')")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Both txs hold their first row lock before either requests the second.
	var firstLocked sync.WaitGroup
	firstLocked.Add(2)

	run := func(first, second int) error {
		var arrived bool
		arrive := func() { // exactly once, even on early error returns
			if !arrived {
				arrived = true
				firstLocked.Done()
			}
		}

		return store.ExecTx(ctx, func(txCtx context.Context) error {
			defer arrive()

			// Superuser-only setting; the test role is a superuser. Keeps detection fast.
			if _, err := store.db.Exec(txCtx, "SET LOCAL deadlock_timeout = '50ms'"); err != nil {
				return err
			}
			const upd = "UPDATE tx_probe SET val = val || 'x' WHERE id = $1"
			if _, err := store.db.Exec(txCtx, upd, first); err != nil {
				return err
			}
			arrive()
			firstLocked.Wait()

			_, err := store.db.Exec(txCtx, upd, second)
			return err
		})
	}

	results := make([]error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); results[0] = run(1, 2) }()
	go func() { defer wg.Done(); results[1] = run(2, 1) }()
	wg.Wait()

	// Postgres aborts exactly one victim; the other proceeds and commits.
	var failed []error
	for _, err := range results {
		if err != nil {
			failed = append(failed, err)
		}
	}
	require.Len(t, failed, 1, "exactly one tx must be the deadlock victim: %v", results)

	requirePgError(t, failed[0], pgerrcode.DeadlockDetected)
	assert.ErrorIs(t, failed[0], ErrConcurrency)

	var vals string
	require.NoError(t, pool.QueryRow(ctx, "SELECT string_agg(val, ',' ORDER BY id) FROM tx_probe").Scan(&vals))
	assert.Equal(t, "ax,bx", vals, "only the surviving tx's updates persist")
}

func TestRealErrors_SerializationFailure(t *testing.T) {
	_, pool := newScratch(t)
	ctx := context.Background()
	mustExec(t, pool, "INSERT INTO tx_probe (id, val) VALUES (1, 'a')")

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()

	var val string
	require.NoError(t, tx.QueryRow(ctx, "SELECT val FROM tx_probe WHERE id = 1").Scan(&val)) // takes the snapshot

	mustExec(t, pool, "UPDATE tx_probe SET val = 'b' WHERE id = 1") // concurrent committed change

	_, err = tx.Exec(ctx, "UPDATE tx_probe SET val = 'c' WHERE id = 1")

	requirePgError(t, err, pgerrcode.SerializationFailure)
	requireMapped(t, ErrorMapper{}.Map(err), err, ErrConcurrency)
}
