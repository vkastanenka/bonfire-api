package db

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store combines generated SQL queries with pool-backed transaction execution.
type Store struct {
	*Queries
	pool *pgxpool.Pool
}

// NewStore returns a Store backed by pool for both standard queries and
// transactional execution.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{Queries: New(ctxDB{pool}), pool: pool}
}

// ExecTx runs fn inside a database transaction, reusing an existing
// transaction in ctx when one is already active. Any error returned by fn or
// transaction handling is normalized through ErrorMapper.
//
// ExecTx must not be nested. Calling it with a ctx that already carries a
// transaction returns ErrNestedTx without running fn.
func (s *Store) ExecTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if IsTx(ctx) {
		return ErrNestedTx
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return fn(context.WithValue(ctx, txKey{}, tx))
	})
	return ErrorMapper{}.Map(err)
}
