//go:build integration

package outbox

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// lostLeaseScenario runs a handler that finishes with handlerErr after another
// worker has taken over its event, and returns the first log record whose
// message is wantMsg. It swaps the global slog default, so callers must not be
// parallel.
func lostLeaseScenario(t *testing.T, handlerErr error, wantMsg string) (*env, uuid.UUID, uuid.UUID, slog.Record) {
	t.Helper()

	logs := captureLogs(t)
	e := newEnv(t)
	id := e.seed(t, 5)
	other := uuid.New()

	started := make(chan struct{})
	release := make(chan struct{})

	w := e.newWorker(t)
	w.RegisterHandler(testType, func(context.Context, []byte) error {
		close(started)
		<-release
		return handlerErr
	})
	startWorker(t, w)

	// Guarantee the blocked handler is unblocked during cleanup so Stop can drain.
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)

	waitSignal(t, started, "handler to start")

	// Another worker takes over: owner, attempt, and a live lease change in one
	// statement, so the event is never due and this worker cannot reclaim it.
	e.exec(t, `UPDATE outbox_events
	           SET locked_by = $2,
	               attempts = attempts + 1,
	               next_attempt_at = now() + interval '1 minute',
	               lease_expires_at = now() + interval '1 minute'
	           WHERE id = $1`, id, other)

	unblock()

	// Wait until the worker attempts finalization and emits the expected log record.
	require.Eventually(t, func() bool { return len(logs.find(wantMsg)) > 0 },
		10*time.Second, 20*time.Millisecond)

	return e, id, other, logs.find(wantMsg)[0]
}

// TestWorker_SuccessAfterLeaseLostLeavesNewerAttemptInCharge verifies that a
// successful handler whose lease was superseded logs a warning and does not
// mark the event processed or disturb the newer holder.
func TestWorker_SuccessAfterLeaseLostLeavesNewerAttemptInCharge(t *testing.T) {
	e, id, other, rec := lostLeaseScenario(t, nil, "failed to mark outbox event processed")

	require.Equal(t, slog.LevelWarn, rec.Level, "a lost lease is a warning, not an error")

	r := e.get(t, id)
	require.Nil(t, r.ProcessedAt, "the stale worker must not mark the event processed")
	require.NotNil(t, r.LockedBy)
	require.Equal(t, other, *r.LockedBy)
	require.EqualValues(t, 2, r.Attempts)
}

// TestWorker_FailureAfterLeaseLostIsNotRecorded verifies that a failed
// handler whose lease was superseded logs a warning and does not overwrite
// LastError or dead-letter state on the newer attempt.
func TestWorker_FailureAfterLeaseLostIsNotRecorded(t *testing.T) {
	e, id, other, rec := lostLeaseScenario(t, errors.New("boom"), "failed to record outbox failure")

	require.Equal(t, slog.LevelWarn, rec.Level)

	r := e.get(t, id)
	require.Nil(t, r.LastError, "the fenced-out failure must not overwrite the row")
	require.Nil(t, r.DeadLetteredAt)
	require.NotNil(t, r.LockedBy)
	require.Equal(t, other, *r.LockedBy)
}
