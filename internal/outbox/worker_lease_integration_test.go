//go:build integration

package outbox_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"bonfire-api/internal/outbox"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// signal is a one-shot event tests use to coordinate with handlers.
type signal struct {
	once sync.Once
	ch   chan struct{}
}

func newSignal() *signal { return &signal{ch: make(chan struct{})} }

func (s *signal) fire() { s.once.Do(func() { close(s.ch) }) }

func (s *signal) wait(t testing.TB, what string) {
	t.Helper()
	select {
	case <-s.ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitForLog(t testing.TB, logs *logBuf, substr string, timeout time.Duration) {
	t.Helper()
	eventually(t, timeout, func() bool { return strings.Contains(logs.String(), substr) },
		"log never contained "+substr)
}

// quietCfg stops polling after the initial drain, so an event whose lease is
// lost or expired is not silently reclaimed by the same worker.
func quietCfg() outbox.Config {
	c := fastCfg()
	c.PollInterval = time.Hour
	c.SweepInterval = time.Hour
	return c
}

// A handler that runs for several lease periods keeps its lease through
// heartbeats; a second worker polling the same table never gets the event.
func TestWorker_HeartbeatKeepsLongHandlerLeased(t *testing.T) {
	noLeaks(t)
	repo, _, pool := newRepo(t)
	id := createEvents(t, repo, testType, 1)[0]

	started, release := newSignal(), newSignal()
	slow := func(ctx context.Context, _ []byte) error {
		started.fire()
		select {
		case <-release.ch:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	startWorker(t, repo, fastCfg(), map[string]outbox.Handler{testType: slow})
	t.Cleanup(release.fire) // runs before the workers stop, so a failed test cannot hang
	started.wait(t, "the slow handler to start")

	rival := newExecLedger(t)
	startWorker(t, repo, fastCfg(), map[string]outbox.Handler{testType: rival.succeed()})

	first := getRow(t, pool, id).LeaseExpiresAt
	if first == nil {
		t.Fatal("event is not leased while its handler runs")
	}

	// Wait until the original 600ms lease would have lapsed without renewals.
	eventually(t, 5*time.Second, func() bool { return dbNow(t, pool).After(*first) },
		"the original lease period never elapsed")

	r := getRow(t, pool, id)
	if r.Attempts != 1 || r.LockedBy == nil || r.ProcessedAt != nil {
		t.Fatalf("event was reclaimed or finalized while its handler was healthy: %+v", r)
	}
	if r.LeaseExpiresAt == nil || !r.LeaseExpiresAt.After(*first) {
		t.Errorf("lease_expires_at never advanced: first %v, now %v", first, r.LeaseExpiresAt)
	}
	if n := len(rival.infos(id)); n != 0 {
		t.Fatalf("the rival worker executed the event %d times", n)
	}

	release.fire()
	waitTerminal(t, pool, []uuid.UUID{id}, 10*time.Second)

	r = getRow(t, pool, id)
	if r.ProcessedAt == nil || r.Attempts != 1 {
		t.Fatalf("row = %+v, want processed on the first attempt", r)
	}
	if n := len(rival.infos(id)); n != 0 {
		t.Fatalf("the rival worker executed the event %d times", n)
	}
}

// Another worker takes the event mid-run. The heartbeat notices, cancels the
// handler's context with ErrLeaseLost, and the worker writes nothing.
func TestWorker_LeaseStolenMidHandlerCancelsHandler(t *testing.T) {
	logs := captureLogs(t)
	noLeaks(t)
	repo, _, pool := newRepo(t)
	id := createEvents(t, repo, testType, 1)[0]

	started := newSignal()
	causes := make(chan error, 1)
	handler := func(ctx context.Context, _ []byte) error {
		started.fire()
		<-ctx.Done()
		causes <- context.Cause(ctx)
		return ctx.Err()
	}

	startWorker(t, repo, quietCfg(), map[string]outbox.Handler{testType: handler})
	started.wait(t, "the handler to start")

	thief := uuid.New()
	stealLease(t, pool, id, thief)

	select {
	case cause := <-causes:
		if !errors.Is(cause, outbox.ErrLeaseLost) {
			t.Fatalf("handler context cause = %v, want ErrLeaseLost", cause)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the handler was never cancelled after its lease was stolen")
	}

	waitForLog(t, logs, "lease lost during execution", 5*time.Second)

	r := getRow(t, pool, id)
	if r.LockedBy == nil || *r.LockedBy != thief || r.Attempts != 2 ||
		r.ProcessedAt != nil || r.DeadLetteredAt != nil || r.LastError != nil {
		t.Fatalf("the stale worker changed the row: %+v", r)
	}
}

// startCancelWaiter runs one event whose handler waits for cancellation and then
// reports success: the work finished even though the lease was lost.
func startCancelWaiter(t *testing.T) (*pgxpool.Pool, uuid.UUID) {
	t.Helper()
	noLeaks(t)
	repo, _, pool := newRepo(t)
	id := createEvents(t, repo, testType, 1)[0]

	started := newSignal()
	handler := func(ctx context.Context, _ []byte) error {
		started.fire()
		<-ctx.Done()
		return nil
	}

	startWorker(t, repo, quietCfg(), map[string]outbox.Handler{testType: handler})
	started.wait(t, "the handler to start")
	return pool, id
}

// A handler that succeeds after its lease was lost still tries to record the
// result. The fencing decides whether the write lands.
func TestWorker_SuccessAfterLeaseLoss(t *testing.T) {
	t.Run("lease expired but not reclaimed: result is recorded", func(t *testing.T) {
		logs := captureLogs(t)
		pool, id := startCancelWaiter(t)

		expireLease(t, pool, id) // the next heartbeat renewal fails
		waitTerminal(t, pool, []uuid.UUID{id}, 10*time.Second)

		r := getRow(t, pool, id)
		if r.ProcessedAt == nil || r.Attempts != 1 {
			t.Fatalf("row = %+v, want processed on attempt 1", r)
		}
		if !strings.Contains(logs.String(), "lease lost but handler succeeded") {
			t.Error("expected the lease-lost-but-succeeded warning")
		}
	})

	t.Run("reclaimed by another worker: result is fenced out", func(t *testing.T) {
		logs := captureLogs(t)
		pool, id := startCancelWaiter(t)

		thief := uuid.New()
		stealLease(t, pool, id, thief)
		waitForLog(t, logs, "failed to mark outbox event as processed", 10*time.Second)

		r := getRow(t, pool, id)
		if r.ProcessedAt != nil || r.Attempts != 2 || r.LockedBy == nil || *r.LockedBy != thief {
			t.Fatalf("the stale success changed the row: %+v", r)
		}
		if !strings.Contains(logs.String(), "lease lost but handler succeeded") {
			t.Error("expected the lease-lost-but-succeeded warning")
		}
	})
}

// A handler that ignores its context cannot be stopped. Once HandlerTimeout
// passes, renewals stop, the lease lapses, and the event runs again. This pins
// the documented at-least-once behavior: handlers must be idempotent, keyed by
// the event id from EventInfo. The stuck run's late result is fenced out.
func TestWorker_HandlerIgnoringContextRunsAgain(t *testing.T) {
	logs := captureLogs(t)
	noLeaks(t)
	repo, _, pool := newRepo(t)
	led := newExecLedger(t)
	id := createEvents(t, repo, testType, 1)[0]

	cfg := fastCfg()
	cfg.HandlerTimeout = 300 * time.Millisecond

	release := newSignal()
	handler := func(ctx context.Context, _ []byte) error {
		if led.record(ctx).Attempt == 1 {
			<-release.ch // ignores ctx on purpose
		}
		return nil
	}

	startWorker(t, repo, cfg, map[string]outbox.Handler{testType: handler})
	t.Cleanup(release.fire)

	// Attempt 2 finishes while attempt 1 is still stuck.
	waitTerminal(t, pool, []uuid.UUID{id}, 10*time.Second)
	waitForLog(t, logs, "ignored cancellation", 5*time.Second)

	before := getRow(t, pool, id)
	if before.ProcessedAt == nil || before.Attempts != 2 {
		t.Fatalf("row = %+v, want processed by attempt 2", before)
	}

	release.fire()
	waitForLog(t, logs, "failed to mark outbox event as processed", 5*time.Second)

	if after := getRow(t, pool, id); !reflect.DeepEqual(before, after) {
		t.Fatalf("the stuck run's late result changed the row:\nbefore %+v\nafter  %+v", before, after)
	}
	if got := led.attempts(id); !reflect.DeepEqual(got, []int32{1, 2}) {
		t.Fatalf("executions = %v, want [1 2]: the event ran twice", got)
	}
}
