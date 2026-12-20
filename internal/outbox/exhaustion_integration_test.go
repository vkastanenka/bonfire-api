//go:build integration

package outbox

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestMarkFailed_RetriesUntilBudgetSpent verifies that consecutive failures
// advance attempts up to max_attempts, dead-letter on the final failure, and
// release the lease.
func TestMarkFailed_RetriesUntilBudgetSpent(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	ctx := context.Background()
	id := e.seed(t, 2)
	w := uuid.New()

	// Consume the full retry budget across two failed claims.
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

// TestSweeper_DeadLettersEventThatBurnedEveryAttempt verifies that an event
// whose final attempt lease expired is dead-lettered once, invalidates the
// expired lease, and is idempotent on subsequent sweeps.
func TestSweeper_DeadLettersEventThatBurnedEveryAttempt(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	ctx := context.Background()
	id := e.seed(t, 2)
	w := uuid.New()

	// Burn both attempts and expire the final lease so no worker can reclaim it.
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

	// Finalizing after sweeper dead-lettering must fail with ErrLeaseLost.
	_, err = e.repo.MarkProcessed(ctx, leaseFor(last, w))
	require.ErrorIs(t, err, ErrLeaseLost)

	again, err := e.repo.DeadLetterExhausted(ctx, maxBatchSize)
	require.NoError(t, err)
	require.Empty(t, again, "sweeping twice must not touch the event again")
}

// TestSweeper_KeepsPreviousError verifies that sweeping an exhausted event
// preserves the error message recorded from an earlier failed attempt.
func TestSweeper_KeepsPreviousError(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	ctx := context.Background()
	id := e.seed(t, 2)
	w := uuid.New()

	// Record a failure on attempt 1, then reclaim and expire attempt 2.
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

// TestSweeper_LeavesLiveFinalAttemptAlone verifies that an unexpired lease on
// the final attempt is not dead-lettered and can still complete.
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

// TestSweeper_IgnoresEventsThatStillHaveAttempts verifies that unclaimed
// events with remaining attempts are never dead-lettered regardless of due time.
func TestSweeper_IgnoresEventsThatStillHaveAttempts(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	due := e.seedDue(t, testType, time.Minute)    // attempts left, due now
	waiting := e.seedDue(t, testType, -time.Hour) // attempts left, retry in the future

	swept, err := e.repo.DeadLetterExhausted(context.Background(), maxBatchSize)

	require.NoError(t, err)
	require.Empty(t, swept)
	require.Nil(t, e.get(t, due).DeadLetteredAt)
	require.Nil(t, e.get(t, waiting).DeadLetteredAt)
}

// TestSweeper_IgnoresProcessedEvents verifies that already-processed events
// are excluded even after their old retry/lease timestamp falls in the past.
func TestSweeper_IgnoresProcessedEvents(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	ctx := context.Background()
	id := e.seed(t, 1)
	w := uuid.New()

	ev := e.claimOne(t, w) // the only attempt
	_, err := e.repo.MarkProcessed(ctx, leaseFor(ev, w))
	require.NoError(t, err)

	// Time passes: the old lease deadline is now in the past.
	e.exec(t, `UPDATE outbox_events SET next_attempt_at = now() - interval '1 second' WHERE id = $1`, id)

	swept, err := e.repo.DeadLetterExhausted(ctx, maxBatchSize)

	require.NoError(t, err)
	require.Empty(t, swept)
	r := e.get(t, id)
	require.NotNil(t, r.ProcessedAt)
	require.Nil(t, r.DeadLetteredAt)
}
