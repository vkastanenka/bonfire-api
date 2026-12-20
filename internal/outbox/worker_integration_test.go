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

func TestWorker_RetriesUntilSuccess(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.seed(t, 5)

	var calls atomic.Int32
	w := e.newWorker(t)
	w.RegisterHandler(testType, func(context.Context, []byte) error {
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

func TestWorker_ReclaimsEventFromDeadWorker(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.seed(t, 5)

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

func TestWorker_SweepsEventThatCrashedOnFinalAttempt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.seed(t, 1)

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

func TestWorker_InvalidPayloadDeadLettersImmediately(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.seed(t, 5)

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
