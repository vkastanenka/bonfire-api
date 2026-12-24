//go:build integration

package db

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// scratchSchema holds throwaway tables with explicitly named constraints so
// error-mapping tests can assert on exact constraint names. It is deliberately
// independent of the application schema.
const scratchSchema = `
CREATE TABLE tx_probe (
	id  bigserial PRIMARY KEY,
	val text NOT NULL
);

CREATE TABLE uniq_probe (
	id    bigserial PRIMARY KEY,
	email text NOT NULL,
	CONSTRAINT uniq_probe_email_key UNIQUE (email)
);

CREATE TABLE fk_parent (
	id bigint PRIMARY KEY
);

CREATE TABLE fk_child (
	id        bigserial PRIMARY KEY,
	parent_id bigint NOT NULL,
	CONSTRAINT fk_child_parent_fkey
		FOREIGN KEY (parent_id) REFERENCES fk_parent (id)
);

CREATE TABLE check_probe (
	id  bigserial PRIMARY KEY,
	qty int NOT NULL,
	CONSTRAINT check_probe_qty_positive CHECK (qty > 0)
);

CREATE TABLE deferred_probe (
	id        bigserial PRIMARY KEY,
	parent_id bigint NOT NULL,
	CONSTRAINT deferred_probe_parent_fkey
		FOREIGN KEY (parent_id) REFERENCES fk_parent (id)
		DEFERRABLE INITIALLY DEFERRED
);
`

// newPool returns a pool on a private database cloned from the migrated
// template. It also asserts, at cleanup, that no connection is still checked
// out, which catches transactions that never release on error or panic paths.
func newPool(t testing.TB) *pgxpool.Pool {
	t.Helper()

	pool := testServer.NewDB(t)

	// Cleanups run LIFO: this check runs before NewDB's cleanup closes the pool.
	// It polls because pgxpool destroys broken connections (cancelled or killed
	// mid-query) asynchronously, so the count can lag the release by a moment.
	// A connection that is never released never drops, so real leaks still fail.
	t.Cleanup(func() {
		assert.Eventually(t, func() bool {
			return pool.Stat().AcquiredConns() == 0
		}, 2*time.Second, 10*time.Millisecond,
			"connections still acquired at test end (leaked tx or rows)")
	})

	return pool
}

// newStore returns a Store on a fresh private database.
func newStore(t testing.TB) (*Store, *pgxpool.Pool) {
	t.Helper()
	pool := newPool(t)
	return NewStore(pool), pool
}

// newScratch is newStore plus the scratch tables from scratchSchema.
func newScratch(t testing.TB) (*Store, *pgxpool.Pool) {
	t.Helper()
	store, pool := newStore(t)
	execScript(t, pool, scratchSchema)
	return store, pool
}

// mustExec runs one statement and fails the test on error.
func mustExec(t testing.TB, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	_, err := pool.Exec(context.Background(), sql, args...)
	require.NoError(t, err)
}

// execScript runs a multi-statement script over the simple protocol, the same
// way pgtest applies migrations.
func execScript(t testing.TB, pool *pgxpool.Pool, script string) {
	t.Helper()
	ctx := context.Background()

	conn, err := pool.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()

	_, err = conn.Conn().PgConn().Exec(ctx, script).ReadAll()
	require.NoError(t, err)
}
