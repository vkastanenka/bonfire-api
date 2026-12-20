//go:build integration

package outbox

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestMarkFailed_RetriesUntilBudgetSpent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	id := e.seed(t, 2)
	w := uuid.New()

	for attempt := 1; attempt <= 2; attempt++ {
		ev := e.claimOne(t, w)
		dead, err := e.repo.MarkFailed(ctx, leaseFor(ev, w), Failure{Err: errors.New("boom")})
		require.NoError(t, err)
		require.Equal(t, attempt == 2, dead, "only the final attempt dead-letters")
	}

	r := e.get(t, id)
	require.NotNil(t, r.DeadLetteredAt)
	require.Nil(t, r.LockedBy)
	require.EqualValues(t, 2, r.Attempts)
	require.Equal(t, "boom", *r.LastError)
	require.Empty(t, e.claim(t, w, 1), "a dead-lettered event is never claimed again")
}

func TestSweeper_DeadLettersEventThatBurnedEveryAttempt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	id := e.seed(t, 2)
	w := uuid.New()

	e.claimOne(t, w)
	e.expireLease(t, id)
	last := e.claimOne(t, w)
	require.EqualValues(t, 2, last.Attempts)
	e.expireLease(t, id)

	require.Empty(t, e.claim(t, uuid.New(), 1), "budget spent, so it can never be claimed")

	swept, err := e.repo.DeadLetterExhausted(ctx, maxBatchSize)
	require.NoError(t, err)
	require.Len(t, swept, 1)
	require.Equal(t, id, swept[0].ID)
	require.Equal(t, testType, swept[0].Type)
	require.EqualValues(t, 2, swept[0].Attempts)
	require.EqualValues(t, 2, swept[0].MaxAttempts)
	require.Equal(t, "lease expired on final attempt", swept[0].LastError)

	r := e.get(t, id)
	require.NotNil(t, r.DeadLetteredAt)
	require.Nil(t, r.LockedBy)

	_, err = e.repo.MarkProcessed(ctx, leaseFor(last, w))
	require.ErrorIs(t, err, ErrLeaseLost)

	again, err := e.repo.DeadLetterExhausted(ctx, maxBatchSize)
	require.NoError(t, err)
	require.Empty(t, again, "sweeping twice must not touch the event again")
}

func TestSweeper_LeavesLiveFinalAttemptAlone(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	id := e.seed(t, 1)
	w := uuid.New()

	ev := e.claimOne(t, w)

	swept, err := e.repo.DeadLetterExhausted(ctx, maxBatchSize)
	require.NoError(t, err)
	require.Empty(t, swept)

	r := e.get(t, id)
	require.Nil(t, r.DeadLetteredAt)
	require.NotNil(t, r.LockedBy)

	_, err = e.repo.MarkProcessed(ctx, leaseFor(ev, w))
	require.NoError(t, err, "the live final attempt can still finish")
}

func TestSweeper_KeepsPreviousError(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	id := e.seed(t, 2)
	w := uuid.New()

	first := e.claimOne(t, w)
	_, err := e.repo.MarkFailed(ctx, leaseFor(first, w), Failure{Err: errors.New("boom")})
	require.NoError(t, err)

	e.claimOne(t, w)
	e.expireLease(t, id)

	swept, err := e.repo.DeadLetterExhausted(ctx, maxBatchSize)
	require.NoError(t, err)
	require.Len(t, swept, 1)
	require.Equal(t, "lease expired on final attempt; previous error: boom", swept[0].LastError)
}
