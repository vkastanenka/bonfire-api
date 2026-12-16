//go:build integration

package outbox_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"bonfire-api/internal/outbox"

	"github.com/google/uuid"
)

// newJanitor uses 30s retention. Seeded terminal rows are a minute old, so they
// are expired; freshenTerminal rows are inside the window.
func newJanitor(repo *outbox.Repository, batch int32) *outbox.Janitor {
	j := outbox.NewJanitor(repo, outbox.JanitorConfig{
		ProcessedRetention:  30 * time.Second,
		DeadLetterRetention: 30 * time.Second,
		BatchSize:           batch,
	})
	j.SetPause(time.Millisecond)
	return j
}

func TestJanitor_Sweep_DeletesOnlyExpiredTerminalRows(t *testing.T) {
	repo, _, pool := newRepo(t)
	ctx := context.Background()

	ids := map[state]uuid.UUID{}
	for _, st := range allStates {
		ids[st] = seed(t, pool, st).ID
	}
	freshProcessed := seed(t, pool, stateProcessed).ID
	freshenTerminal(t, pool, freshProcessed)
	freshDead := seed(t, pool, stateDeadLettered).ID
	freshenTerminal(t, pool, freshDead)

	newJanitor(repo, 100).Sweep(ctx)

	for st, id := range ids {
		wantGone := st == stateProcessed || st == stateDeadLettered
		if got := !rowExists(t, pool, id); got != wantGone {
			t.Errorf("%s deleted = %v, want %v", st, got, wantGone)
		}
	}
	if !rowExists(t, pool, freshProcessed) || !rowExists(t, pool, freshDead) {
		t.Error("rows inside the retention window were deleted")
	}
}

func TestJanitor_Sweep_DrainsBacklogInBatches(t *testing.T) {
	repo, _, pool := newRepo(t)
	for range 25 {
		seed(t, pool, stateProcessed)
	}

	newJanitor(repo, 10).Sweep(context.Background()) // batches of 10, 10, 5

	if n := countRows(t, pool); n != 0 {
		t.Fatalf("%d rows left, want 0", n)
	}
}

// A sweep stops after maxBatchesPerSweep (100) batches and warns, so a huge
// backlog cannot monopolize the table; the next sweep continues.
func TestJanitor_Sweep_SaturationIsBoundedAndWarns(t *testing.T) {
	repo, _, pool := newRepo(t)
	logs := captureLogs(t)
	for range 150 {
		seed(t, pool, stateProcessed)
	}

	j := newJanitor(repo, 1)
	j.Sweep(context.Background())

	if n := countRows(t, pool); n != 50 {
		t.Fatalf("%d rows left after one sweep, want 50", n)
	}
	if !strings.Contains(logs.String(), "backlog likely remains") {
		t.Error("expected a saturation warning")
	}

	j.Sweep(context.Background())
	if n := countRows(t, pool); n != 0 {
		t.Fatalf("%d rows left after the second sweep, want 0", n)
	}
}

type fakeLag struct {
	typ string
	lag time.Duration
	err error
}

func (f *fakeLag) oldestDue(context.Context) (string, time.Duration, error) {
	return f.typ, f.lag, f.err
}

func TestJanitor_LagWarning(t *testing.T) {
	const warning = "outbox event overdue"
	ctx := context.Background()

	t.Run("below threshold stays quiet", func(t *testing.T) {
		repo, _, _ := newRepo(t)
		logs := captureLogs(t)
		f := &fakeLag{typ: "x", lag: 9 * time.Minute}
		j := newJanitor(repo, 100)
		j.SetOldestDue(f.oldestDue)

		j.Sweep(ctx)

		if strings.Contains(logs.String(), warning) {
			t.Fatal("warned below the threshold")
		}
	})

	t.Run("cooldown suppresses repeats and recovery resets it", func(t *testing.T) {
		repo, _, _ := newRepo(t)
		logs := captureLogs(t)
		f := &fakeLag{typ: "x", lag: 11 * time.Minute}
		j := newJanitor(repo, 100)
		j.SetOldestDue(f.oldestDue)

		j.Sweep(ctx)
		if got := strings.Count(logs.String(), warning); got != 1 {
			t.Fatalf("warnings after first sweep = %d, want 1", got)
		}

		j.Sweep(ctx) // still lagging, inside the cooldown
		if got := strings.Count(logs.String(), warning); got != 1 {
			t.Fatalf("warnings during cooldown = %d, want 1", got)
		}

		f.lag = 0 // recovery
		j.Sweep(ctx)
		f.lag = 12 * time.Minute // a new incident reports immediately
		j.Sweep(ctx)
		if got := strings.Count(logs.String(), warning); got != 2 {
			t.Fatalf("warnings after a new incident = %d, want 2", got)
		}
	})

	t.Run("a failing lag check does not stop purging", func(t *testing.T) {
		repo, _, pool := newRepo(t)
		logs := captureLogs(t)
		s := seed(t, pool, stateProcessed)
		f := &fakeLag{err: errors.New("lag query failed")}
		j := newJanitor(repo, 100)
		j.SetOldestDue(f.oldestDue)

		j.Sweep(ctx)

		if rowExists(t, pool, s.ID) {
			t.Fatal("purge did not run after the lag check failed")
		}
		if !strings.Contains(logs.String(), "failed to check outbox lag") {
			t.Fatal("lag check failure was not logged")
		}
	})
}

func TestRepository_OldestDue(t *testing.T) {
	repo, _, pool := newRepo(t)
	ctx := context.Background()

	// None of these are claimable, so nothing is due.
	seed(t, pool, stateBackoff)
	seed(t, pool, stateLeasedLive)
	seed(t, pool, stateFinalExpired) // attempts exhausted; only the sweep handles it
	seed(t, pool, stateProcessed)
	seed(t, pool, stateDeadLettered)

	typ, lag, err := repo.OldestDue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if typ != "" || lag != 0 {
		t.Fatalf("OldestDue = (%q, %v), want nothing due", typ, lag)
	}

	// The check deliberately ignores handler types, so an unhandled type that is
	// overdue is the one reported.
	unhandled := seedType(t, pool, statePending, "unhandled.event")
	mustExec(t, pool,
		`UPDATE outbox_events SET next_attempt_at = now() - interval '10 minutes' WHERE id = $1`, unhandled.ID)
	seed(t, pool, statePending) // due, but only a second old

	typ, lag, err = repo.OldestDue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if typ != "unhandled.event" || lag < 9*time.Minute || lag > 11*time.Minute {
		t.Fatalf("OldestDue = (%q, %v), want unhandled.event ~10m", typ, lag)
	}
}

func TestJanitor_StartStop(t *testing.T) {
	noLeaks(t)
	repo, _, pool := newRepo(t)
	s := seed(t, pool, stateProcessed)

	j := outbox.NewJanitor(repo, outbox.JanitorConfig{
		Interval:            20 * time.Millisecond,
		ProcessedRetention:  30 * time.Second,
		DeadLetterRetention: 30 * time.Second,
	})
	j.Start(context.Background())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		j.Stop(ctx)
	})

	eventually(t, 5*time.Second, func() bool { return !rowExists(t, pool, s.ID) },
		"janitor never purged the expired row")
}
