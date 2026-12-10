package db

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// txKey prevents context value collisions with external packages storing
// values under string or shared keys.
type txKey struct{}

// IsTx reports whether ctx carries an active pgx.Tx inserted by ExecTx.
func IsTx(ctx context.Context) bool {
	_, ok := ctx.Value(txKey{}).(pgx.Tx)
	return ok
}

// ctxDB adapts a *pgxpool.Pool to DBTX while dynamically routing each query
// through an active pgx.Tx in ctx when present.
type ctxDB struct {
	pool *pgxpool.Pool
}

// Compile-time proof that ctxDB satisfies the generated sqlc DBTX interface.
var _ DBTX = ctxDB{}

// conn returns the active pgx.Tx from ctx if one exists, falling back to the
// underlying pool for non transactional queries.
func (c ctxDB) conn(ctx context.Context) DBTX {
	if tx, ok := ctx.Value(txKey{}).(pgx.Tx); ok {
		return tx
	}
	return c.pool
}

// Exec runs a statement that does not return rows on the active transaction or pool.
func (c ctxDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return c.conn(ctx).Exec(ctx, sql, args...)
}

// Query runs a query that returns rows on the active transaction or pool.
func (c ctxDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return c.conn(ctx).Query(ctx, sql, args...)
}

// QueryRow runs a query expected to return at most one row on the active
// transaction or pool.
func (c ctxDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return c.conn(ctx).QueryRow(ctx, sql, args...)
}

// CopyFrom streams bulk rows into a table using the active transaction or pool.
func (c ctxDB) CopyFrom(ctx context.Context, table pgx.Identifier, cols []string, src pgx.CopyFromSource) (int64, error) {
	return c.conn(ctx).CopyFrom(ctx, table, cols, src)
}
