//go:build integration

package outbox_test

import (
	"context"
	"errors"
	"testing"

	"bonfire-api/internal/outbox"
)

func TestCreate_Atomicity(t *testing.T) {
	ctx := context.Background()
	errRollback := errors.New("force rollback")

	t.Run("rollback discards every event in the transaction", func(t *testing.T) {
		repo, store, pool := newRepo(t)
		a, b := newEvent(t), newEvent(t)

		err := store.ExecTx(ctx, func(ctx context.Context) error {
			if err := repo.Create(ctx, a); err != nil {
				return err
			}
			if err := repo.Create(ctx, b); err != nil {
				return err
			}
			return errRollback
		})
		if err == nil {
			t.Fatal("ExecTx returned nil, want the rollback error")
		}
		if rowExists(t, pool, a.ID) || rowExists(t, pool, b.ID) {
			t.Fatal("events survived a rolled-back transaction")
		}
	})

	t.Run("commit keeps every event", func(t *testing.T) {
		repo, store, pool := newRepo(t)
		a, b := newEvent(t), newEvent(t)

		err := store.ExecTx(ctx, func(ctx context.Context) error {
			if err := repo.Create(ctx, a); err != nil {
				return err
			}
			return repo.Create(ctx, b)
		})
		if err != nil {
			t.Fatalf("ExecTx: %v", err)
		}
		if !rowExists(t, pool, a.ID) || !rowExists(t, pool, b.ID) {
			t.Fatal("committed events are missing")
		}
	})

	// Documents the foot-gun called out on Repository.Create: using the outer
	// context inside ExecTx commits independently of the transaction.
	t.Run("outer context escapes the transaction", func(t *testing.T) {
		repo, store, pool := newRepo(t)
		e := newEvent(t)

		_ = store.ExecTx(ctx, func(_ context.Context) error {
			if err := repo.Create(ctx, e); err != nil { // outer ctx, deliberately
				return err
			}
			return errRollback
		})
		if !rowExists(t, pool, e.ID) {
			t.Fatal("expected the event to survive because it ignored the transaction")
		}
	})
}

func TestCreate_Defaults(t *testing.T) {
	repo, _, pool := newRepo(t)
	e := newEvent(t)

	if err := repo.Create(context.Background(), e); err != nil {
		t.Fatal(err)
	}

	r := getRow(t, pool, e.ID)
	if r.Attempts != 0 || r.LockedBy != nil || r.LeaseExpiresAt != nil ||
		r.ProcessedAt != nil || r.DeadLetteredAt != nil || r.LastError != nil {
		t.Fatalf("new event must be pending and unleased: %+v", r)
	}
	if !r.NextAttemptAt.Equal(r.CreatedAt) {
		t.Fatalf("next_attempt_at %v should equal created_at %v (due immediately)", r.NextAttemptAt, r.CreatedAt)
	}
	approxFromNow(t, pool, "created_at", &r.CreatedAt, 0)
	if r.MaxAttempts != e.MaxAttempts || r.Type != e.Type {
		t.Fatalf("stored %+v, want type %q max_attempts %d", r, e.Type, e.MaxAttempts)
	}
}

func TestCreateBatch(t *testing.T) {
	ctx := context.Background()
	errRollback := errors.New("force rollback")

	t.Run("duplicate id aborts the whole batch", func(t *testing.T) {
		repo, _, pool := newRepo(t)
		x, y := newEvent(t), newEvent(t)
		dup := *x

		if err := repo.CreateBatch(ctx, []*outbox.Event{x, y, &dup}); err == nil {
			t.Fatal("CreateBatch succeeded with a duplicate id")
		}
		if n := countRows(t, pool); n != 0 {
			t.Fatalf("%d rows persisted from a failed batch, want 0", n)
		}
	})

	t.Run("rollback discards the batch", func(t *testing.T) {
		repo, store, pool := newRepo(t)
		batch := []*outbox.Event{newEvent(t), newEvent(t), newEvent(t)}

		err := store.ExecTx(ctx, func(ctx context.Context) error {
			if err := repo.CreateBatch(ctx, batch); err != nil {
				return err
			}
			return errRollback
		})
		if err == nil {
			t.Fatal("ExecTx returned nil, want the rollback error")
		}
		if n := countRows(t, pool); n != 0 {
			t.Fatalf("%d rows survived a rolled-back batch", n)
		}
	})

	t.Run("commit inserts every event as pending", func(t *testing.T) {
		repo, store, pool := newRepo(t)
		batch := make([]*outbox.Event, 50)
		for i := range batch {
			batch[i] = newEvent(t)
		}

		if err := store.ExecTx(ctx, func(ctx context.Context) error {
			return repo.CreateBatch(ctx, batch)
		}); err != nil {
			t.Fatal(err)
		}

		if n := countRows(t, pool); n != len(batch) {
			t.Fatalf("%d rows, want %d", n, len(batch))
		}
		for _, e := range batch {
			r := getRow(t, pool, e.ID)
			if r.Attempts != 0 || r.LockedBy != nil || !r.NextAttemptAt.Equal(r.CreatedAt) {
				t.Fatalf("event %s not stored as pending: %+v", e.ID, r)
			}
		}
	})

	t.Run("empty batch is a no-op", func(t *testing.T) {
		repo, _, pool := newRepo(t)
		if err := repo.CreateBatch(ctx, nil); err != nil {
			t.Fatal(err)
		}
		if n := countRows(t, pool); n != 0 {
			t.Fatalf("%d rows, want 0", n)
		}
	})
}
