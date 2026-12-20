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

// fail returns a representative retryable Failure for fencing tests.
func fail() Failure {
	return Failure{Err: errors.New("boom"), RetryDelay: time.Second}
}

// TestFencing_StaleWorkerCannotFinalizeAfterReclaim verifies that once another
// worker reclaims an expired lease, the original holder cannot process, fail,
// or release the event, and only the active holder can finalize it.
func TestFencing_StaleWorkerCannotFinalizeAfterReclaim(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	ctx := context.Background()
	id := e.seed(t, 5)
	w1, w2 := uuid.New(), uuid.New()

	// Claim with w1, expire the lease, then reclaim with w2 (attempt 2).
	stale := e.claimOne(t, w1)
	e.expireLease(t, id)
	fresh := e.claimOne(t, w2)

	// Stale mutations must all be rejected without disturbing w2's lease.
	_, err := e.repo.MarkProcessed(ctx, leaseFor(stale, w1))
	require.ErrorIs(t, err, ErrLeaseLost)

	_, err = e.repo.MarkFailed(ctx, leaseFor(stale, w1), fail())
	require.ErrorIs(t, err, ErrLeaseLost)

	n, err := e.repo.ReleaseBatch(ctx, []Lease{leaseFor(stale, w1)})
	require.NoError(t, err)
	require.Zero(t, n)

	r := e.get(t, id)
	require.Nil(t, r.ProcessedAt)
	require.Nil(t, r.DeadLetteredAt)
	require.EqualValues(t, 2, r.Attempts)
	require.Equal(t, w2, *r.LockedBy)

	// Active holder can still complete the event and clear the lock.
	_, err = e.repo.MarkProcessed(ctx, leaseFor(fresh, w2))
	require.NoError(t, err)
	require.NotNil(t, e.get(t, id).ProcessedAt)
	require.Nil(t, e.get(t, id).LockedBy, "finalizing must release the lease")
}

// TestFencing_SameWorkerReclaimInvalidatesOldAttempt verifies that a worker
// reclaiming its own expired event invalidates leases from prior attempts.
func TestFencing_SameWorkerReclaimInvalidatesOldAttempt(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	ctx := context.Background()
	id := e.seed(t, 5)
	w := uuid.New()

	// Reclaim under the same worker ID to advance the attempt counter.
	old := e.claimOne(t, w)
	e.expireLease(t, id)
	current := e.claimOne(t, w)

	// Earlier attempt lease must be rejected across all terminal/release paths.
	_, err := e.repo.MarkProcessed(ctx, leaseFor(old, w))
	require.ErrorIs(t, err, ErrLeaseLost)

	_, err = e.repo.MarkFailed(ctx, leaseFor(old, w), fail())
	require.ErrorIs(t, err, ErrLeaseLost)

	n, err := e.repo.ReleaseBatch(ctx, []Lease{leaseFor(old, w)})
	require.NoError(t, err)
	require.Zero(t, n)

	// Current attempt remains valid.
	_, err = e.repo.MarkProcessed(ctx, leaseFor(current, w))
	require.NoError(t, err)
}

// TestFencing_LateFinalizeSucceedsIfNobodyReclaimed verifies that lease
// expiration alone does not invalidate a lease until another claim supersedes it.
func TestFencing_LateFinalizeSucceedsIfNobodyReclaimed(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	id := e.seed(t, 5)
	w := uuid.New()

	ev := e.claimOne(t, w)
	e.expireLease(t, id)

	// Finalize after expiry while the lease is still uncontested.
	_, err := e.repo.MarkProcessed(context.Background(), leaseFor(ev, w))

	require.NoError(t, err)
	require.NotNil(t, e.get(t, id).ProcessedAt)
}

// TestFencing_WorkerIDDistinguishesHoldersWithEqualAttempts verifies that
// fencing checks WorkerID as well as attempt number when a lease is released
// and re-claimed at the same attempt count.
func TestFencing_WorkerIDDistinguishesHoldersWithEqualAttempts(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	ctx := context.Background()
	e.seed(t, 5)
	w1, w2 := uuid.New(), uuid.New()

	// Release w1's lease so w2 can acquire the event at the same attempt number.
	released := e.claimOne(t, w1)
	n, err := e.repo.ReleaseBatch(ctx, []Lease{leaseFor(released, w1)})
	require.NoError(t, err)
	require.EqualValues(t, 1, n)

	current := e.claimOne(t, w2)
	require.Equal(t, released.Attempts, current.Attempts)

	// Previous holder's lease must fail even though the attempt matches.
	_, err = e.repo.MarkProcessed(ctx, leaseFor(released, w1))
	require.ErrorIs(t, err, ErrLeaseLost)

	_, err = e.repo.MarkFailed(ctx, leaseFor(released, w1), fail())
	require.ErrorIs(t, err, ErrLeaseLost)

	// Current holder can still finalize normally.
	_, err = e.repo.MarkProcessed(ctx, leaseFor(current, w2))
	require.NoError(t, err)
}
