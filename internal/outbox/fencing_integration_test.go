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

func fail() Failure {
	return Failure{Err: errors.New("boom"), RetryDelay: time.Second}
}

func TestFencing_StaleWorkerCannotFinalizeAfterReclaim(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	id := e.seed(t, 5)
	w1, w2 := uuid.New(), uuid.New()

	stale := e.claimOne(t, w1)
	e.expireLease(t, id)
	fresh := e.claimOne(t, w2)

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

	_, err = e.repo.MarkProcessed(ctx, leaseFor(fresh, w2))
	require.NoError(t, err)
	require.NotNil(t, e.get(t, id).ProcessedAt)
	require.Nil(t, e.get(t, id).LockedBy, "finalizing must release the lease")
}

func TestFencing_SameWorkerReclaimInvalidatesOldAttempt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	id := e.seed(t, 5)
	w := uuid.New()

	old := e.claimOne(t, w)
	e.expireLease(t, id)
	current := e.claimOne(t, w)

	_, err := e.repo.MarkProcessed(ctx, leaseFor(old, w))
	require.ErrorIs(t, err, ErrLeaseLost)

	_, err = e.repo.MarkFailed(ctx, leaseFor(old, w), fail())
	require.ErrorIs(t, err, ErrLeaseLost)

	n, err := e.repo.ReleaseBatch(ctx, []Lease{leaseFor(old, w)})
	require.NoError(t, err)
	require.Zero(t, n)

	_, err = e.repo.MarkProcessed(ctx, leaseFor(current, w))
	require.NoError(t, err)
}

func TestFencing_LateFinalizeSucceedsIfNobodyReclaimed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.seed(t, 5)
	w := uuid.New()

	ev := e.claimOne(t, w)
	e.expireLease(t, id)

	_, err := e.repo.MarkProcessed(context.Background(), leaseFor(ev, w))

	require.NoError(t, err)
	require.NotNil(t, e.get(t, id).ProcessedAt)
}

func TestFencing_WorkerIDDistinguishesHoldersWithEqualAttempts(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.seed(t, 5)
	w1, w2 := uuid.New(), uuid.New()

	released := e.claimOne(t, w1)
	n, err := e.repo.ReleaseBatch(ctx, []Lease{leaseFor(released, w1)})
	require.NoError(t, err)
	require.EqualValues(t, 1, n)

	current := e.claimOne(t, w2)
	require.Equal(t, released.Attempts, current.Attempts)

	_, err = e.repo.MarkProcessed(ctx, leaseFor(released, w1))
	require.ErrorIs(t, err, ErrLeaseLost)

	_, err = e.repo.MarkFailed(ctx, leaseFor(released, w1), fail())
	require.ErrorIs(t, err, ErrLeaseLost)

	_, err = e.repo.MarkProcessed(ctx, leaseFor(current, w2))
	require.NoError(t, err)
}
