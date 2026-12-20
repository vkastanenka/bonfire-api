//go:build integration

package outbox

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestShutdown_InFlightHandlerFinishesAndRecordsResult verifies that Stop
// waits for an active handler without canceling its context, records the
// completion result before returning, and never exits early.
func TestShutdown_InFlightHandlerFinishesAndRecordsResult(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	id := e.seed(t, 5)

	started := make(chan struct{})
	release := make(chan struct{})
	ctxErr := make(chan error, 1)

	w := e.newWorker(t)
	w.RegisterHandler(testType, func(ctx context.Context, _ []byte) error {
		close(started)
		<-release
		ctxErr <- ctx.Err()
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	startWorkerCtx(ctx, t, w)

	// Ensure the blocked handler is always released so test cleanup cannot hang.
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)

	waitSignal(t, started, "handler to start")

	// Trigger worker cancellation and begin draining in the background.
	cancel()

	sctx, scancel := context.WithTimeout(context.Background(), w.DrainTimeout())
	defer scancel()
	stopped := make(chan struct{})
	go func() {
		w.Stop(sctx)
		close(stopped)
	}()

	// Confirm Stop blocks while the handler is still in flight.
	require.Never(t, func() bool {
		select {
		case <-stopped:
			return true
		default:
			return false
		}
	}, 200*time.Millisecond, 20*time.Millisecond, "Stop must wait for the in-flight handler")

	unblock()
	waitSignal(t, stopped, "Stop to return")

	require.NoError(t, <-ctxErr, "shutdown must not cancel a running handler")
	require.NotNil(t, e.get(t, id).ProcessedAt, "the result must be recorded before Stop returns")
}

// TestShutdown_ClaimedButUnstartedEventIsReleasedWithAttemptRefunded verifies
// that events claimed right before shutdown are released cleanly without
// consuming an attempt or invoking their handler.
func TestShutdown_ClaimedButUnstartedEventIsReleasedWithAttemptRefunded(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	id := e.seed(t, 5)

	var handled atomic.Int32
	w := e.newWorker(t)
	w.RegisterHandler(testType, func(context.Context, []byte) error {
		handled.Add(1)
		return nil
	})

	// Cancel the worker context immediately after claim so dispatch is aborted.
	ctx, cancel := context.WithCancel(context.Background())
	var claimed atomic.Bool
	w.afterClaim = func() {
		claimed.Store(true)
		cancel()
	}
	startWorkerCtx(ctx, t, w)

	require.Eventually(t, claimed.Load, 10*time.Second, 10*time.Millisecond)
	stopWorker(t, w)

	require.Zero(t, handled.Load(), "an unstarted event must never reach its handler")

	r := e.get(t, id)
	require.Zero(t, r.Attempts, "the aborted claim must not burn an attempt")
	require.Nil(t, r.LockedBy)
	require.Nil(t, r.ProcessedAt)

	// Confirm the refunded event can be claimed normally by another worker.
	ev := e.claimOne(t, uuid.New())
	require.Equal(t, id, ev.ID)
	require.EqualValues(t, 1, ev.Attempts)
}

// TestShutdown_StopReturnsWhenItsContextExpires verifies that Stop aborts
// waiting and returns once its caller-supplied context times out.
func TestShutdown_StopReturnsWhenItsContextExpires(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	e.seed(t, 5)

	started := make(chan struct{})
	release := make(chan struct{})

	w := e.newWorker(t)
	w.RegisterHandler(testType, func(context.Context, []byte) error {
		close(started)
		<-release
		return nil
	})
	startWorker(t, w)

	// Unblock the handler during cleanup so t.Cleanup's stopWorker can drain it.
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })

	waitSignal(t, started, "handler to start")

	// Use a short deadline so Stop times out while the handler remains blocked.
	sctx, scancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer scancel()
	stopped := make(chan struct{})
	go func() {
		w.Stop(sctx)
		close(stopped)
	}()

	waitSignal(t, stopped, "Stop to give up once its context expired")
}
