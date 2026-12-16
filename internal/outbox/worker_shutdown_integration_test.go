//go:build integration

package outbox_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"bonfire-api/internal/outbox"
)

// Stop waits for in-flight handlers, which run detached from the shutdown
// context, and records their results before returning.
func TestWorker_StopDrainsInFlightHandlers(t *testing.T) {
	noLeaks(t)
	repo, _, pool := newRepo(t)
	ids := createEvents(t, repo, testType, 4)

	var started, cancelled atomic.Int32
	handler := func(ctx context.Context, _ []byte) error {
		started.Add(1)
		select {
		case <-time.After(400 * time.Millisecond):
		case <-ctx.Done():
			cancelled.Add(1)
		}
		return nil
	}

	w := outbox.NewWorker(repo, fastCfg())
	w.RegisterHandler(testType, handler)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)

	eventually(t, 5*time.Second, func() bool { return started.Load() == 4 }, "all four handlers to start")

	cancel() // the shutdown signal
	stopCtx, stop := context.WithTimeout(context.Background(), w.DrainTimeout())
	defer stop()
	w.Stop(stopCtx)

	if stopCtx.Err() != nil {
		t.Fatal("Stop did not finish within DrainTimeout")
	}
	if n := cancelled.Load(); n != 0 {
		t.Errorf("%d handlers were cancelled by shutdown; they should drain", n)
	}

	// No waiting: Stop returning means every result is already recorded.
	for _, id := range ids {
		r := getRow(t, pool, id)
		if r.ProcessedAt == nil || r.Attempts != 1 || r.LockedBy != nil {
			t.Errorf("event %s not finalized before Stop returned: %+v", id, r)
		}
	}
}

// Shutdown that lands after a claim but before dispatch hands every leased
// event back and refunds the attempt, so shutdown never burns a retry.
func TestWorker_ShutdownBetweenClaimAndDispatchReleasesLeases(t *testing.T) {
	noLeaks(t)
	repo, _, pool := newRepo(t)
	led := newExecLedger(t)
	ids := createEvents(t, repo, testType, 3)

	w := outbox.NewWorker(repo, fastCfg())
	w.RegisterHandler(testType, led.succeed())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var hookRan atomic.Bool
	var leasedAtHook atomic.Int32
	w.SetAfterClaim(func() {
		var n int
		err := pool.QueryRow(context.Background(),
			`SELECT count(*) FROM outbox_events WHERE locked_by IS NOT NULL`).Scan(&n)
		if err == nil {
			leasedAtHook.Store(int32(n))
		}
		hookRan.Store(true)
		cancel()
	})
	w.Start(ctx)

	// Without this the test could pass vacuously if Stop beat the first claim.
	eventually(t, 5*time.Second, hookRan.Load, "the first claim")

	stopCtx, stop := context.WithTimeout(context.Background(), w.DrainTimeout())
	defer stop()
	w.Stop(stopCtx)

	if n := leasedAtHook.Load(); n != 3 {
		t.Fatalf("%d events were leased at the hook, want 3 (the claim must have happened)", n)
	}
	for _, id := range ids {
		r := getRow(t, pool, id)
		if r.Attempts != 0 || r.LockedBy != nil || r.LeaseExpiresAt != nil ||
			r.ProcessedAt != nil || r.DeadLetteredAt != nil {
			t.Errorf("event %s was not cleanly released: %+v", id, r)
		}
		if n := len(led.infos(id)); n != 0 {
			t.Errorf("event %s ran %d times; unstarted events must not run", id, n)
		}
	}
}

// A panic in the poller loop is recovered by the supervisor and the loop
// restarts. The panic strikes right after a claim, so that claim is orphaned:
// its lease lapses and the events are reclaimed, costing one attempt each.
func TestWorker_SupervisorRestartsPollerAfterPanic(t *testing.T) {
	logs := captureLogs(t)
	noLeaks(t)
	repo, _, pool := newRepo(t)
	led := newExecLedger(t)
	ids := createEvents(t, repo, testType, 2)

	var panicked atomic.Bool
	startWorker(t, repo, fastCfg(), map[string]outbox.Handler{testType: led.succeed()},
		func(w *outbox.Worker) {
			w.SetAfterClaim(func() {
				if panicked.CompareAndSwap(false, true) {
					panic("poller boom")
				}
			})
		})

	waitTerminal(t, pool, ids, 15*time.Second)

	out := logs.String()
	if !strings.Contains(out, "supervised loop panicked; restarting") || !strings.Contains(out, "poller boom") {
		t.Error("expected the supervisor's panic log")
	}
	for _, id := range ids {
		r := getRow(t, pool, id)
		if r.ProcessedAt == nil || r.Attempts != 2 {
			t.Errorf("event %s = %+v, want processed on attempt 2 (the orphaned claim was attempt 1)", id, r)
		}
	}
}
