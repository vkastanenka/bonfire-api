package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"bonfire-api/internal/errs"
)

// newTestStore returns a Store and a fresh table that is dropped after the test.
// The table's unique constraint is deferred, so duplicates fail at COMMIT.
func newTestStore(t *testing.T) (*Store, string) {
	t.Helper()

	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}

	ctx := context.Background()
	pool, err := NewPool(ctx, PoolConfig{ConnString: dsn})
	if err != nil {
		t.Fatalf("NewPool() error = %v", err)
	}
	t.Cleanup(pool.Close)

	table := fmt.Sprintf("store_test_%d", time.Now().UnixNano())
	_, err = pool.Exec(ctx, "CREATE TABLE "+table+" (id int UNIQUE DEFERRABLE INITIALLY DEFERRED)")
	if err != nil {
		t.Fatalf("create table: %v", err)
	}
	// Cleanups run last-in first-out, so this runs before pool.Close.
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, "DROP TABLE "+table); err != nil {
			t.Errorf("drop table: %v", err)
		}
	})

	return NewStore(pool), table
}

// insert writes through the Store's routing layer, as generated queries do.
func insert(ctx context.Context, s *Store, table string, id int) error {
	_, err := s.db.Exec(ctx, "INSERT INTO "+table+" (id) VALUES ($1)", id)
	return err
}

// committed counts rows visible outside any transaction.
func committed(t *testing.T, s *Store, table string) int {
	t.Helper()

	var n int
	err := s.pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n)
	if err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return n
}

func assertCommitted(t *testing.T, s *Store, table string, want int) {
	t.Helper()

	if got := committed(t, s, table); got != want {
		t.Errorf("committed rows = %d, want %d", got, want)
	}
}

func TestStoreExecTxCommits(t *testing.T) {
	s, table := newTestStore(t)

	err := s.ExecTx(context.Background(), func(ctx context.Context) error {
		if !IsTx(ctx) {
			t.Error("IsTx() = false inside ExecTx")
		}
		if err := insert(ctx, s, table, 1); err != nil {
			return err
		}
		// Not visible to other connections until commit.
		assertCommitted(t, s, table, 0)
		return nil
	})
	if err != nil {
		t.Fatalf("ExecTx() error = %v", err)
	}

	assertCommitted(t, s, table, 1)
}

func TestStoreExecTxRollsBack(t *testing.T) {
	domain := errs.FailedPrecondition("TEST_DOMAIN", "Domain error.")
	plain := errors.New("boom")

	tests := []struct {
		name   string
		fnErr  error
		wantIs error
	}{
		{"domain error is preserved", domain, domain},
		{"unknown error is mapped", plain, ErrInternal},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, table := newTestStore(t)

			err := s.ExecTx(context.Background(), func(ctx context.Context) error {
				if err := insert(ctx, s, table, 1); err != nil {
					return err
				}
				return tt.fnErr
			})

			if !errors.Is(err, tt.wantIs) {
				t.Errorf("ExecTx() error = %v, want %v", err, tt.wantIs)
			}
			if !errors.Is(err, tt.fnErr) {
				t.Errorf("ExecTx() error = %v, want it to wrap %v", err, tt.fnErr)
			}
			assertCommitted(t, s, table, 0)
		})
	}
}

func TestStoreExecTxPanicRollsBack(t *testing.T) {
	s, table := newTestStore(t)

	func() {
		defer func() {
			if r := recover(); r != "boom" {
				t.Errorf("recover() = %v, want boom", r)
			}
		}()

		_ = s.ExecTx(context.Background(), func(ctx context.Context) error {
			if err := insert(ctx, s, table, 1); err != nil {
				return err
			}
			panic("boom")
		})
	}()

	assertCommitted(t, s, table, 0)
	if n := s.pool.Stat().AcquiredConns(); n != 0 {
		t.Errorf("acquired conns = %d, want 0", n)
	}
}

func TestStoreExecTxCommitError(t *testing.T) {
	s, table := newTestStore(t)

	err := s.ExecTx(context.Background(), func(ctx context.Context) error {
		if err := insert(ctx, s, table, 1); err != nil {
			return err
		}
		return insert(ctx, s, table, 1) // rejected only at COMMIT
	})

	if !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("ExecTx() error = %v, want %v", err, ErrAlreadyExists)
	}
	assertCommitted(t, s, table, 0)
}

func TestStoreExecTxCanceledContext(t *testing.T) {
	s, _ := newTestStore(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	called := false
	err := s.ExecTx(ctx, func(context.Context) error {
		called = true
		return nil
	})

	if !errors.Is(err, ErrCanceled) {
		t.Errorf("ExecTx() error = %v, want %v", err, ErrCanceled)
	}
	if called {
		t.Error("fn was called with a canceled context")
	}
}

func TestStoreExecTxNested(t *testing.T) {
	domain := errs.FailedPrecondition("TEST_DOMAIN", "Domain error.")

	tests := []struct {
		name        string
		innerErr    error // returned by the inner fn
		ignoreInner bool  // outer fn discards the inner error
		outerErr    error // returned by the outer fn after the inner call
		wantErr     error
		wantRows    int
	}{
		{name: "both succeed", wantRows: 2},
		{name: "inner error rolls back both", innerErr: domain, wantErr: domain},
		{name: "outer error rolls back both", outerErr: domain, wantErr: domain},
		// Documents a pitfall: there are no savepoints.
		{name: "ignored inner error still commits", innerErr: domain, ignoreInner: true, wantRows: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, table := newTestStore(t)

			err := s.ExecTx(context.Background(), func(ctx context.Context) error {
				if err := insert(ctx, s, table, 1); err != nil {
					return err
				}

				innerErr := s.ExecTx(ctx, func(ctx context.Context) error {
					if err := insert(ctx, s, table, 2); err != nil {
						return err
					}
					return tt.innerErr
				})
				// An inner success must not commit on its own.
				assertCommitted(t, s, table, 0)

				if innerErr != nil && !tt.ignoreInner {
					return innerErr
				}
				return tt.outerErr
			})

			if !errors.Is(err, tt.wantErr) {
				t.Errorf("ExecTx() error = %v, want %v", err, tt.wantErr)
			}
			assertCommitted(t, s, table, tt.wantRows)
		})
	}
}
