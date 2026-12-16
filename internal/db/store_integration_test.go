//go:build integration

package db

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"bonfire-api/internal/errs"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func countRows(t testing.TB, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n))
	return n
}

func insertProbe(ctx context.Context, db DBTX, val string) error {
	_, err := db.Exec(ctx, "INSERT INTO tx_probe (val) VALUES ($1)", val)
	return err
}

func currentTxid(ctx context.Context, db DBTX) (int64, error) {
	var id int64
	err := db.QueryRow(ctx, "SELECT txid_current()").Scan(&id)
	return id, err
}

// ---------------------------------------------------------------------------
// commit / rollback
// ---------------------------------------------------------------------------

func TestExecTx_CommitMakesRowsVisible(t *testing.T) {
	store, pool := newScratch(t)

	err := store.ExecTx(context.Background(), func(txCtx context.Context) error {
		return insertProbe(txCtx, store.db, "a")
	})

	require.NoError(t, err)
	assert.Equal(t, 1, countRows(t, pool, "tx_probe"))
}

func TestExecTx_ErrorRollsBackAndIsMapped(t *testing.T) {
	store, pool := newScratch(t)
	boom := errors.New("boom")

	err := store.ExecTx(context.Background(), func(txCtx context.Context) error {
		require.NoError(t, insertProbe(txCtx, store.db, "a"))
		return boom
	})

	requireMapped(t, err, boom, ErrInternal)
	assert.Zero(t, countRows(t, pool, "tx_probe"), "failed tx must not persist rows")
}

func TestExecTx_AppErrorPassesThroughUnchanged(t *testing.T) {
	store, pool := newScratch(t)
	own := errs.InvalidArgument("SVC_BAD_INPUT", "bad input")

	err := store.ExecTx(context.Background(), func(txCtx context.Context) error {
		require.NoError(t, insertProbe(txCtx, store.db, "a"))
		return own
	})

	assert.True(t, err == own, "an *errs.Error from fn must be returned as the same value")
	assert.Zero(t, countRows(t, pool, "tx_probe"))
}

func TestExecTx_RawPgErrorIsMapped(t *testing.T) {
	store, pool := newScratch(t)
	mustExec(t, pool, "INSERT INTO uniq_probe (email) VALUES ('a@x.io')")

	err := store.ExecTx(context.Background(), func(txCtx context.Context) error {
		require.NoError(t, insertProbe(txCtx, store.db, "kept-only-if-commit"))
		_, err := store.db.Exec(txCtx, "INSERT INTO uniq_probe (email) VALUES ('a@x.io')")
		return err
	})

	require.ErrorIs(t, err, ErrAlreadyExists)

	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr, "the original pg error must stay reachable")
	assert.Equal(t, pgerrcode.UniqueViolation, pgErr.Code)
	assert.Equal(t, "uniq_probe_email_key", pgErr.ConstraintName)

	assert.Zero(t, countRows(t, pool, "tx_probe"), "earlier statements in the tx must roll back")
}

func TestExecTx_PanicRollsBackAndPropagates(t *testing.T) {
	store, pool := newScratch(t)

	require.PanicsWithValue(t, "kaboom", func() {
		_ = store.ExecTx(context.Background(), func(txCtx context.Context) error {
			require.NoError(t, insertProbe(txCtx, store.db, "a"))
			panic("kaboom")
		})
	})

	assert.Zero(t, countRows(t, pool, "tx_probe"))
	// newPool's cleanup additionally asserts the connection was released.
}

// A deferred constraint only fails at COMMIT; that failure must be mapped too.
func TestExecTx_CommitTimeFailureIsMapped(t *testing.T) {
	store, pool := newScratch(t)

	err := store.ExecTx(context.Background(), func(txCtx context.Context) error {
		// Succeeds now; the FK is checked at commit.
		_, err := store.db.Exec(txCtx, "INSERT INTO deferred_probe (parent_id) VALUES (999)")
		return err
	})

	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, pgerrcode.ForeignKeyViolation, pgErr.Code)
	assert.Equal(t, "deferred_probe_parent_fkey", pgErr.ConstraintName)

	require.NotNil(t, errs.As(err), "commit failures must be normalized")
	// Pins decision 4: unmapped FK violations are Internal. Update if that changes.
	assert.ErrorIs(t, err, ErrInternal)
	assert.Zero(t, countRows(t, pool, "deferred_probe"))
}

// Swallowing a statement error aborts the tx. Returning nil afterwards must
// not look like success: pgx reports the commit as a rollback.
func TestExecTx_SwallowedErrorDoesNotSilentlyCommit(t *testing.T) {
	store, pool := newScratch(t)
	mustExec(t, pool, "INSERT INTO uniq_probe (email) VALUES ('a@x.io')")

	err := store.ExecTx(context.Background(), func(txCtx context.Context) error {
		require.NoError(t, insertProbe(txCtx, store.db, "a"))
		_, _ = store.db.Exec(txCtx, "INSERT INTO uniq_probe (email) VALUES ('a@x.io')") // swallowed
		return nil
	})

	require.Error(t, err)
	assert.ErrorIs(t, err, pgx.ErrTxCommitRollback)
	assert.ErrorIs(t, err, ErrInternal)
	assert.Zero(t, countRows(t, pool, "tx_probe"))
}

// ---------------------------------------------------------------------------
// isolation and routing
// ---------------------------------------------------------------------------

func TestExecTx_UncommittedWritesAreInvisibleOutside(t *testing.T) {
	store, pool := newScratch(t)

	err := store.ExecTx(context.Background(), func(txCtx context.Context) error {
		require.NoError(t, insertProbe(txCtx, store.db, "a"))

		var inside int
		require.NoError(t, store.db.QueryRow(txCtx, "SELECT count(*) FROM tx_probe").Scan(&inside))
		assert.Equal(t, 1, inside, "the tx sees its own write")
		assert.Zero(t, countRows(t, pool, "tx_probe"), "other connections must not")
		return nil
	})

	require.NoError(t, err)
	assert.Equal(t, 1, countRows(t, pool, "tx_probe"))
}

func TestExecTx_QueriesShareOneTransaction(t *testing.T) {
	store, _ := newScratch(t)
	ctx := context.Background()

	assert.False(t, IsTx(ctx))

	var first, second int64
	err := store.ExecTx(ctx, func(txCtx context.Context) error {
		assert.True(t, IsTx(txCtx))

		var err error
		if first, err = currentTxid(txCtx, store.db); err != nil {
			return err
		}
		second, err = currentTxid(txCtx, store.db)
		return err
	})
	require.NoError(t, err)
	assert.Equal(t, first, second, "queries inside fn must share one transaction")

	// Outside a tx every statement is its own implicit transaction.
	a, err := currentTxid(ctx, store.db)
	require.NoError(t, err)
	b, err := currentTxid(ctx, store.db)
	require.NoError(t, err)
	assert.NotEqual(t, a, b)
	assert.NotEqual(t, first, a)
}

// ---------------------------------------------------------------------------
// misuse
// ---------------------------------------------------------------------------

func TestExecTx_NestedCallIsRejected(t *testing.T) {
	store, pool := newScratch(t)
	innerRan := false

	err := store.ExecTx(context.Background(), func(txCtx context.Context) error {
		require.NoError(t, insertProbe(txCtx, store.db, "a"))

		return store.ExecTx(txCtx, func(context.Context) error {
			innerRan = true
			return nil
		})
	})

	require.ErrorIs(t, err, ErrNestedTx)
	assert.False(t, innerRan, "fn must not run for a nested call")
	assert.Zero(t, countRows(t, pool, "tx_probe"), "the outer tx must roll back")
}

// Documents the hazard: a txCtx that escapes fn is dead once ExecTx returns.
func TestExecTx_TxCtxIsUnusableAfterReturn(t *testing.T) {
	store, _ := newScratch(t)

	var escaped context.Context
	require.NoError(t, store.ExecTx(context.Background(), func(txCtx context.Context) error {
		escaped = txCtx
		return nil
	}))

	_, err := store.db.Exec(escaped, "SELECT 1")
	require.ErrorIs(t, err, pgx.ErrTxClosed)

	assert.ErrorIs(t, ErrorMapper{}.Map(err), ErrInternal)
}

// ---------------------------------------------------------------------------
// context handling
// ---------------------------------------------------------------------------

func TestExecTx_BeginFailureWithCanceledContext(t *testing.T) {
	store, _ := newScratch(t)
	ran := false

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := store.ExecTx(ctx, func(context.Context) error {
		ran = true
		return nil
	})

	require.ErrorIs(t, err, ErrCanceled)
	assert.False(t, ran, "fn must not run when the tx cannot begin")
}

func TestExecTx_CancelMidTransactionRollsBack(t *testing.T) {
	store, pool := newScratch(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	start := time.Now()
	err := store.ExecTx(ctx, func(txCtx context.Context) error {
		require.NoError(t, insertProbe(txCtx, store.db, "a"))
		cancel()
		_, err := store.db.Exec(txCtx, "SELECT pg_sleep(10)")
		return err
	})

	require.ErrorIs(t, err, ErrCanceled)
	assert.Less(t, time.Since(start), 5*time.Second)
	assert.Zero(t, countRows(t, pool, "tx_probe"))
}

// ---------------------------------------------------------------------------
// concurrency
// ---------------------------------------------------------------------------

func TestExecTx_ConcurrentTransactionsDoNotInterfere(t *testing.T) {
	store, pool := newScratch(t)

	const n = 20 // equals the pool's MaxConns in pgtest, so every tx holds a connection at once
	results := make([]error, n)
	seen := make([]int, n)

	// Nobody may commit or roll back until everyone has inserted and counted,
	// otherwise a tx could legitimately see another's committed row.
	var inserted, counted sync.WaitGroup
	inserted.Add(n)
	counted.Add(n)

	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()

			// Arrive at each barrier exactly once, even on early error returns,
			// so one failing tx cannot hang the rest.
			var arrivedInserted, arrivedCounted bool
			arrive := func(wg *sync.WaitGroup, flag *bool) {
				if !*flag {
					*flag = true
					wg.Done()
				}
			}

			results[i] = store.ExecTx(context.Background(), func(txCtx context.Context) error {
				defer arrive(&inserted, &arrivedInserted)
				defer arrive(&counted, &arrivedCounted)

				if err := insertProbe(txCtx, store.db, fmt.Sprintf("row-%d", i)); err != nil {
					return err
				}
				arrive(&inserted, &arrivedInserted)
				inserted.Wait() // every tx now has an uncommitted row

				if err := store.db.QueryRow(txCtx, "SELECT count(*) FROM tx_probe").Scan(&seen[i]); err != nil {
					return err
				}
				arrive(&counted, &arrivedCounted)
				counted.Wait() // nobody finishes until everyone has counted

				if i%2 == 1 {
					return errors.New("odd rows roll back")
				}
				return nil
			})
		}()
	}
	wg.Wait()

	for i := range n {
		assert.Equal(t, 1, seen[i], "tx %d must see only its own uncommitted row", i)
		if i%2 == 0 {
			assert.NoError(t, results[i], "tx %d", i)
		} else {
			assert.ErrorIs(t, results[i], ErrInternal, "tx %d", i)
		}
	}
	assert.Equal(t, n/2, countRows(t, pool, "tx_probe"), "only even txs commit")
}
