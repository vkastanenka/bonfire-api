//go:build integration

package db

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHarness_ScratchSchemaApplied(t *testing.T) {
	_, pool := newScratch(t)

	for _, table := range []string{
		"tx_probe", "uniq_probe", "fk_parent", "fk_child", "check_probe", "deferred_probe",
	} {
		var n int
		err := pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n)
		require.NoError(t, err, table)
		require.Zero(t, n, table)
	}
}

func TestHarness_DatabasesAreIsolated(t *testing.T) {
	_, poolA := newScratch(t)
	_, poolB := newScratch(t)

	mustExec(t, poolA, "INSERT INTO tx_probe (val) VALUES ('a')")

	var a, b int
	ctx := context.Background()
	require.NoError(t, poolA.QueryRow(ctx, "SELECT count(*) FROM tx_probe").Scan(&a))
	require.NoError(t, poolB.QueryRow(ctx, "SELECT count(*) FROM tx_probe").Scan(&b))
	require.Equal(t, 1, a)
	require.Equal(t, 0, b)
}

func TestHarness_StoreQueriesRunThroughPool(t *testing.T) {
	store, _ := newScratch(t)

	var one int
	err := store.pool.QueryRow(context.Background(), "SELECT 1").Scan(&one)
	require.NoError(t, err)
	require.Equal(t, 1, one)
}
