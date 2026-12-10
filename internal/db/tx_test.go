package db

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// fakeTx records which methods are called. The embedded nil pgx.Tx satisfies
// the rest of the interface.
type fakeTx struct {
	pgx.Tx
	calls []string
}

func (f *fakeTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	f.calls = append(f.calls, "Exec")
	return pgconn.CommandTag{}, nil
}

func (f *fakeTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	f.calls = append(f.calls, "Query")
	return nil, nil
}

func (f *fakeTx) QueryRow(context.Context, string, ...any) pgx.Row {
	f.calls = append(f.calls, "QueryRow")
	return nil
}

func (f *fakeTx) CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error) {
	f.calls = append(f.calls, "CopyFrom")
	return 0, nil
}

func TestIsTx(t *testing.T) {
	tests := []struct {
		name string
		ctx  context.Context
		want bool
	}{
		{"empty context", context.Background(), false},
		{"with transaction", context.WithValue(context.Background(), txKey{}, &fakeTx{}), true},
		{"wrong value type", context.WithValue(context.Background(), txKey{}, "tx"), false},
		{"nil value", context.WithValue(context.Background(), txKey{}, nil), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsTx(tt.ctx); got != tt.want {
				t.Fatalf("IsTx() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCtxDBConn(t *testing.T) {
	pool := &pgxpool.Pool{} // only compared, never used
	c := ctxDB{pool}

	t.Run("falls back to pool", func(t *testing.T) {
		if got := c.conn(context.Background()); got != DBTX(pool) {
			t.Fatalf("conn() = %T, want the pool", got)
		}
	})

	t.Run("prefers transaction", func(t *testing.T) {
		tx := &fakeTx{}
		ctx := context.WithValue(context.Background(), txKey{}, tx)

		if got := c.conn(ctx); got != DBTX(tx) {
			t.Fatalf("conn() = %T, want the transaction", got)
		}
	})
}

func TestCtxDBRoutesToTx(t *testing.T) {
	tx := &fakeTx{}
	ctx := context.WithValue(context.Background(), txKey{}, tx)
	c := ctxDB{} // a nil pool would panic if any call reached it

	_, _ = c.Exec(ctx, "")
	_, _ = c.Query(ctx, "")
	_ = c.QueryRow(ctx, "")
	_, _ = c.CopyFrom(ctx, nil, nil, nil)

	want := []string{"Exec", "Query", "QueryRow", "CopyFrom"}
	if !slices.Equal(tx.calls, want) {
		t.Fatalf("calls = %v, want %v", tx.calls, want)
	}
}
