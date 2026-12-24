//go:build integration

package db

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCtxDB_Query_RoutesThroughTx(t *testing.T) {
	store, pool := newScratch(t)
	db := ctxDB{pool}
	ctx := context.Background()

	vals := func(ctx context.Context) []string {
		t.Helper()
		rows, err := db.Query(ctx, "SELECT val FROM tx_probe ORDER BY id")
		require.NoError(t, err)
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return out
	}

	err := store.ExecTx(ctx, func(txCtx context.Context) error {
		require.NoError(t, insertProbe(txCtx, db, "a"))

		assert.Equal(t, []string{"a"}, vals(txCtx), "the tx sees its own write")
		assert.Empty(t, vals(ctx), "a ctx without the tx must not")
		return nil
	})

	require.NoError(t, err)
	assert.Equal(t, []string{"a"}, vals(ctx))
}

func TestCtxDB_CopyFrom(t *testing.T) {
	store, pool := newScratch(t)
	db := ctxDB{pool}
	ctx := context.Background()

	copyThree := func(ctx context.Context) (int64, error) {
		return db.CopyFrom(ctx, pgx.Identifier{"tx_probe"}, []string{"val"},
			pgx.CopyFromRows([][]any{{"a"}, {"b"}, {"c"}}))
	}

	t.Run("outside a tx it uses the pool", func(t *testing.T) {
		before := countRows(t, pool, "tx_probe")

		n, err := copyThree(ctx)

		require.NoError(t, err)
		assert.EqualValues(t, 3, n)
		assert.Equal(t, before+3, countRows(t, pool, "tx_probe"))
	})

	t.Run("inside a tx it commits with the tx", func(t *testing.T) {
		before := countRows(t, pool, "tx_probe")

		err := store.ExecTx(ctx, func(txCtx context.Context) error {
			_, err := copyThree(txCtx)
			return err
		})

		require.NoError(t, err)
		assert.Equal(t, before+3, countRows(t, pool, "tx_probe"))
	})

	t.Run("inside a tx it rolls back with the tx", func(t *testing.T) {
		before := countRows(t, pool, "tx_probe")

		err := store.ExecTx(ctx, func(txCtx context.Context) error {
			if _, err := copyThree(txCtx); err != nil {
				return err
			}
			return errors.New("abort")
		})

		require.Error(t, err)
		assert.Equal(t, before, countRows(t, pool, "tx_probe"), "copied rows must roll back")
	})
}
