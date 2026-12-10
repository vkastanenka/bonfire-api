package db

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store provides queries and transaction management.
type Store struct {
	*Queries
	pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{Queries: New(ctxDB{pool}), pool: pool}
}

// ExecTx runs fn in a transaction, joining the one in ctx if present.
func (s *Store) ExecTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if IsTx(ctx) {
		return fn(ctx)
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return fn(context.WithValue(ctx, txKey{}, tx))
	})
	return ErrorMapper{}.Map(err)
}
