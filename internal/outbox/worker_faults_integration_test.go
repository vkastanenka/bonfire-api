//go:build integration

package outbox_test

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"bonfire-api/internal/outbox"

	"github.com/google/uuid"
)

var errDB = errors.New("connection reset")

// faultStore wraps the real repository. Each hook receives the 1-based call
// number for its operation and returns an error to inject, or nil to pass the
// call through to Postgres. Injected errors never reach the database, which is
// what a client-side network failure looks like.
type faultStore struct {
	*outbox.Repository
	claimErr, renewErr, markErr, failErr func(call int) error
	claims, renews, marks, fails         atomic.Int32
}

func failFirst(n int, err error) func(int) error {
	return func(call int) error {
		if call <= n {
			return err
		}
		return nil
	}
}

func failAlways(err error) func(int) error { return failFirst(1<<30, err) }

func (f *faultStore) ClaimPending(ctx context.Context, w uuid.UUID, d time.Duration, types []string, limit int32) ([]*outbox.Event, error) {
	n := int(f.claims.Add(1))
	if f.claimErr != nil {
		if err := f.claimErr(n); err != nil {
			return nil, err
		}
	}
	return f.Repository.ClaimPending(ctx, w, d, types, limit)
}

func (f *faultStore) RenewLease(ctx context.Context, l outbox.Lease, d time.Duration) error {
	n := int(f.renews.Add(1))
	if f.renewErr != nil {
		if err := f.renewErr(n); err != nil {
			return err
		}
	}
	return f.Repository.RenewLease(ctx, l, d)
}

func (f *faultStore) MarkProcessed(ctx context.Context, l outbox.Lease) (time.Duration, error) {
	n := int(f.marks.Add(1))
	if f.markErr != nil {
		if err := f.markErr(n); err != nil {
			return 0, err
		}
	}
	return f.Repository.MarkProcessed(ctx, l)
}

func (f *faultStore) Fail(ctx context.Context, l outbox.Lease, fl outbox.Failure) (bool, error) {
	n := int(f.fails.Add(1))
	if f.failErr != nil {
		if err := f.failErr(n); err != nil {
			return false, err
		}
	}
	return f.Repository.Fail(ctx, l, fl)
}

func startFaultWorker(
	t *testing.T, store *faultStore, cfg outbox.Config, handlers map[string]outbox.Handler,
) *outbox.Worker {
	t.Helper()

	w := outbox.NewWorkerWithStore(store, cfg)
	for typ, h := range handlers {
		w.RegisterHandler(typ, h)
	}

	ctx, cancel := context.WithCancel(context.Background())
	w.Start(ctx)

	t.Cleanup(func() {
		cancel()
		stopCtx, stop := context.WithTimeout(context.Background(), w.DrainTimeout()+5*time.Second)
		defer stop()
		w.Stop(stopCtx)
	})
	return w
}

// longLeaseCfg uses a 1.5s lease (heartbeat every 500ms), which leaves a wide
// timing margin for the heartbeat tests on a loaded machine.
func longLeaseCfg(base outbox.Config) outbox.Config {
	base.LeaseDuration = 1500 * time.Millisecond
	return base
}

// One failed renewal inside the lease window is retried on the next heartbeat.
// The handler is never cancelled and the event finishes on its first attempt.
func TestWorker_TransientRenewFailureIsRetried(t *testing.T) {
	logs := captureLogs(t)
	noLeaks(t)
	repo, _, pool := newRepo(t)
	id := createEvents(t, repo, testType, 1)[0]

	store := &faultStore{Repository: repo, renewErr: failFirst(1, errDB)}

	// Runs until three renewals have been attempted, so it spans the failed one
	// and two that reach the database.
	handler := func(ctx context.Context, _ []byte) error {
		for store.renews.Load() < 3 {
			select {
			case <-ctx.Done():
				return context.Cause(ctx)
			case <-time.After(10 * time.Millisecond):
			}
		}
		return nil
	}

	startFaultWorker(t, store, longLeaseCfg(fastCfg()), map[string]outbox.Handler{testType: handler})
	waitTerminal(t, pool, []uuid.UUID{id}, 15*time.Second)

	r := getRow(t, pool, id)
	if r.ProcessedAt == nil || r.Attempts != 1 || r.LastError != nil {
		t.Fatalf("row = %+v, want processed on attempt 1 with no error", r)
	}
	waitForLog(t, logs, "failed to renew outbox lease; will retry", 5*time.Second)
}

// Renewals that keep failing past the local lease deadline make the worker give
// up the lease: the handler is cancelled with a cause that carries both
// ErrLeaseLost and the underlying database error, and nothing is written.
func TestWorker_RenewFailuresPastDeadlineCancelHandler(t *testing.T) {
	logs := captureLogs(t)
	noLeaks(t)
	repo, _, pool := newRepo(t)
	id := createEvents(t, repo, testType, 1)[0]

	store := &faultStore{Repository: repo, renewErr: failAlways(errDB)}

	started := newSignal()
	causes := make(chan error, 1)
	handler := func(ctx context.Context, _ []byte) error {
		started.fire()
		<-ctx.Done()
		causes <- context.Cause(ctx)
		return ctx.Err()
	}

	startFaultWorker(t, store, longLeaseCfg(quietCfg()), map[string]outbox.Handler{testType: handler})
	started.wait(t, "the handler to start")

	select {
	case cause := <-causes:
		if !errors.Is(cause, outbox.ErrLeaseLost) || !errors.Is(cause, errDB) {
			t.Fatalf("cause = %v, want it to wrap both ErrLeaseLost and the database error", cause)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the handler was never cancelled although every renewal failed")
	}

	waitForLog(t, logs, "lease lost during execution", 5*time.Second)
	if n := store.renews.Load(); n < 3 {
		t.Errorf("only %d renewals attempted; cancellation must wait for the local deadline", n)
	}

	r := getRow(t, pool, id)
	if r.Attempts != 1 || r.ProcessedAt != nil || r.DeadLetteredAt != nil || r.LastError != nil {
		t.Fatalf("the worker wrote to a row whose lease it gave up: %+v", r)
	}
}

// The result write is lost after the handler succeeded. The event stays leased,
// the lease lapses, and the event runs again: at-least-once delivery, which is
// why handlers must be idempotent.
func TestWorker_LostResultWriteRunsEventAgain(t *testing.T) {
	logs := captureLogs(t)
	noLeaks(t)
	repo, _, pool := newRepo(t)
	led := newExecLedger(t)
	id := createEvents(t, repo, testType, 1)[0]

	store := &faultStore{Repository: repo, markErr: failFirst(1, errDB)}

	startFaultWorker(t, store, fastCfg(), map[string]outbox.Handler{testType: led.succeed()})
	waitTerminal(t, pool, []uuid.UUID{id}, 10*time.Second)

	if got := led.attempts(id); !reflect.DeepEqual(got, []int32{1, 2}) {
		t.Fatalf("executions = %v, want [1 2]: the event must run again", got)
	}
	if r := getRow(t, pool, id); r.ProcessedAt == nil || r.Attempts != 2 {
		t.Fatalf("row = %+v, want processed on attempt 2", r)
	}
	waitForLog(t, logs, "failed to mark outbox event as processed", 5*time.Second)
}

// The same lost write on the final attempt: no attempts are left, so the sweep
// dead-letters the event even though its handler succeeded. This is the worst
// case of the at-least-once caveat and belongs in the docs.
func TestWorker_LostResultWriteOnFinalAttemptIsSwept(t *testing.T) {
	noLeaks(t)
	repo, _, pool := newRepo(t)
	led := newExecLedger(t)
	one := int32(1)
	id := createEvents(t, repo, testType, 1, outbox.NewOptions{MaxAttempts: &one})[0]

	store := &faultStore{Repository: repo, markErr: failAlways(errDB)}

	startFaultWorker(t, store, fastCfg(), map[string]outbox.Handler{testType: led.succeed()})
	waitTerminal(t, pool, []uuid.UUID{id}, 10*time.Second)

	r := getRow(t, pool, id)
	if r.DeadLetteredAt == nil || r.ProcessedAt != nil || r.Attempts != 1 ||
		r.LastError == nil || *r.LastError != "lease expired on final attempt" {
		t.Fatalf("row = %+v, want dead-lettered by the sweep", r)
	}
	if got := led.attempts(id); !reflect.DeepEqual(got, []int32{1}) {
		t.Fatalf("executions = %v, want [1]: the work ran once and was still dead-lettered", got)
	}
}

// A lost failure write loses the error text but not the event: the lease lapses
// and the event is retried.
func TestWorker_LostFailureWriteStillRetries(t *testing.T) {
	noLeaks(t)
	repo, _, pool := newRepo(t)
	led := newExecLedger(t)
	id := createEvents(t, repo, testType, 1)[0]

	store := &faultStore{Repository: repo, failErr: failFirst(1, errDB)}

	handler := func(ctx context.Context, _ []byte) error {
		if led.record(ctx).Attempt == 1 {
			return errors.New("handler failed")
		}
		return nil
	}

	startFaultWorker(t, store, fastCfg(), map[string]outbox.Handler{testType: handler})
	waitTerminal(t, pool, []uuid.UUID{id}, 10*time.Second)

	if got := led.attempts(id); !reflect.DeepEqual(got, []int32{1, 2}) {
		t.Fatalf("executions = %v, want [1 2]", got)
	}
	r := getRow(t, pool, id)
	if r.ProcessedAt == nil || r.Attempts != 2 {
		t.Fatalf("row = %+v, want processed on attempt 2", r)
	}
	if r.LastError != nil {
		t.Errorf("last_error = %q; the failed write should have left no trace", *r.LastError)
	}
}

// Claim errors are logged and retried on the next poll; the worker keeps going.
func TestWorker_ClaimErrorsAreRetriedOnNextPoll(t *testing.T) {
	logs := captureLogs(t)
	noLeaks(t)
	repo, _, pool := newRepo(t)
	led := newExecLedger(t)
	ids := createEvents(t, repo, testType, 5)

	store := &faultStore{Repository: repo, claimErr: failFirst(3, errDB)}

	startFaultWorker(t, store, fastCfg(), map[string]outbox.Handler{testType: led.succeed()})
	waitTerminal(t, pool, ids, 10*time.Second)

	if n := store.claims.Load(); n < 4 {
		t.Fatalf("only %d claim attempts; the first three were meant to fail", n)
	}
	waitForLog(t, logs, "failed to claim outbox events", 5*time.Second)
	for _, id := range ids {
		if got := led.attempts(id); !reflect.DeepEqual(got, []int32{1}) {
			t.Errorf("event %s executions = %v, want [1]: a failed claim must not burn an attempt", id, got)
		}
	}
}
