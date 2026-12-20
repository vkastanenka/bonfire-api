//go:build integration

package outbox

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestWorker_RetriesUntilSuccess verifies that a worker retries transient
// handler errors across attempts until a handler call succeeds.
func TestWorker_RetriesUntilSuccess(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	id := e.seed(t, 5)

	var calls atomic.Int32
	w := e.newWorker(t)
	w.RegisterHandler(testType, func(context.Context, []byte) error {
		// Fail the first two attempts before succeeding on the third.
		if calls.Add(1) < 3 {
			return errors.New("transient")
		}
		return nil
	})
	startWorker(t, w)

	r := e.waitFor(t, id, isProcessed)
	require.EqualValues(t, 3, calls.Load())
	require.EqualValues(t, 3, r.Attempts)
}

// TestWorker_RetriesAfterPanic verifies that handler panics are recovered,
// counted as failed attempts, and retried on subsequent polls.
func TestWorker_RetriesAfterPanic(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	id := e.seed(t, 5)

	var calls atomic.Int32
	w := e.newWorker(t)
	w.RegisterHandler(testType, func(context.Context, []byte) error {
		if calls.Add(1) == 1 {
			panic("kaboom")
		}
		return nil
	})
	startWorker(t, w)

	e.waitFor(t, id, isProcessed)
	require.EqualValues(t, 2, calls.Load())
}

// TestWorker_ReclaimsEventFromDeadWorker verifies that once an orphaned lease
// expires, another worker reclaims and processes the event while preserving
// the prior attempt cost.
func TestWorker_ReclaimsEventFromDeadWorker(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	id := e.seed(t, 5)

	// Simulate an abandoned claim whose lease has already expired.
	e.claimOne(t, uuid.New())
	e.expireLease(t, id)

	var calls atomic.Int32
	w := e.newWorker(t)
	w.RegisterHandler(testType, func(context.Context, []byte) error {
		calls.Add(1)
		return nil
	})
	startWorker(t, w)

	r := e.waitFor(t, id, isProcessed)
	require.EqualValues(t, 1, calls.Load())
	require.EqualValues(t, 2, r.Attempts, "the dead worker's claim still cost an attempt")
}

// TestWorker_SweepsEventThatCrashedOnFinalAttempt verifies that the sweeper
// dead-letters an event whose final attempt lease expired without invoking the
// handler again.
func TestWorker_SweepsEventThatCrashedOnFinalAttempt(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	id := e.seed(t, 1)

	// Burn the sole attempt and expire its lease so no worker can reclaim it.
	e.claimOne(t, uuid.New())
	e.expireLease(t, id)

	var calls atomic.Int32
	w := e.newWorker(t)
	w.RegisterHandler(testType, func(context.Context, []byte) error {
		calls.Add(1)
		return nil
	})
	startWorker(t, w)

	r := e.waitFor(t, id, isDeadLettered)
	require.Zero(t, calls.Load(), "no attempts were left to run the handler")
	require.Contains(t, *r.LastError, "lease expired on final attempt")
}

// TestWorker_DeadLettersAfterAttemptBudget verifies that persistent handler
// failures stop after max_attempts and move the event to the dead-letter state.
func TestWorker_DeadLettersAfterAttemptBudget(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	id := e.seed(t, 3)

	var calls atomic.Int32
	w := e.newWorker(t)
	w.RegisterHandler(testType, func(context.Context, []byte) error {
		calls.Add(1)
		return errors.New("boom")
	})
	startWorker(t, w)

	r := e.waitFor(t, id, isDeadLettered)
	require.EqualValues(t, 3, calls.Load(), "exactly the attempt budget, no more")
	require.EqualValues(t, 3, r.Attempts)
	require.Equal(t, "boom", *r.LastError)
}

// TestWorker_FatalErrorDeadLettersImmediately verifies that wrapping ErrFatal
// bypasses remaining retry attempts and dead-letters on the first failure.
func TestWorker_FatalErrorDeadLettersImmediately(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	id := e.seed(t, 5)

	var calls atomic.Int32
	w := e.newWorker(t)
	w.RegisterHandler(testType, func(context.Context, []byte) error {
		calls.Add(1)
		return fmt.Errorf("%w: cannot be fixed by retrying", ErrFatal)
	})
	startWorker(t, w)

	r := e.waitFor(t, id, isDeadLettered)
	require.EqualValues(t, 1, calls.Load())
	require.EqualValues(t, 1, r.Attempts)
}

// TestWorker_InvalidPayloadDeadLettersImmediately verifies that payloads that
// fail typed handler decoding dead-letter without invoking the handler.
func TestWorker_InvalidPayloadDeadLettersImmediately(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	id := e.seed(t, 5)

	// Seeded payload has {"k":1}, so decoding k as a string must fail.
	type wantsString struct {
		K string `json:"k"`
	}

	var calls atomic.Int32
	w := e.newWorker(t)
	w.RegisterHandler(testType, BindHandler(func(context.Context, wantsString) error {
		calls.Add(1)
		return nil
	}))
	startWorker(t, w)

	r := e.waitFor(t, id, isDeadLettered)
	require.Zero(t, calls.Load(), "the typed handler must not see an undecodable payload")
	require.EqualValues(t, 1, r.Attempts)
}
