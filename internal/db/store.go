package db

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store provides database access methods and transaction management.
type Store struct {
	*Queries
	pool *pgxpool.Pool
}

// NewStore initializes a Store configured with dynamic transaction context routing.
func NewStore(pool *pgxpool.Pool) *Store {
	cdb := &ctxDB{pool: pool}
	return &Store{
		Queries: New(cdb),
		pool:    pool,
	}
}

const rollbackTimeout = 2 * time.Second

// ExecTx executes fn within a tx, reusing a tx in ctx or instead beginning a new tx with rollback on error or panic.
func (s *Store) ExecTx(ctx context.Context, fn func(txCtx context.Context) error) error {
	if _, ok := ExtractTx(ctx); ok {
		return fn(ctx)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ErrTXStartFailed().Wrap(err)
	}

	defer func() {
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()

		err := tx.Rollback(rbCtx)
		if err != nil && !errors.Is(err, pgx.ErrTxClosed) && ctx.Err() == nil {
			slog.ErrorContext(ctx, "transaction rollback failed", slog.Any("error", err))
		}
	}()

	if err := fn(InjectTx(ctx, tx)); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return ErrTXCommitFailed().Wrap(err)
	}
	return nil
}
