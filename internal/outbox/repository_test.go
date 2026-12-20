package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestRepository_CreateBatchLimits(t *testing.T) {
	t.Parallel()
	repo := NewRepository(nil)
	ctx := context.Background()

	require.NoError(t, repo.CreateBatch(ctx, nil), "an empty batch is a no-op")

	tooMany := make([]*NewEvent, maxCreateBatchItems+1)
	require.ErrorIs(t, repo.CreateBatch(ctx, tooMany), ErrCreateBatchTooLarge)
}

func TestRepository_ClaimPendingGuards(t *testing.T) {
	t.Parallel()
	repo := NewRepository(nil)
	ctx := context.Background()
	worker := uuid.New()
	types := []string{"t"}

	for _, lease := range []time.Duration{0, -time.Second} {
		_, err := repo.ClaimPending(ctx, worker, lease, types, 1)
		require.ErrorIs(t, err, ErrLeaseDurationInvalid)
	}

	_, err := repo.ClaimPending(ctx, worker, time.Minute, types, maxBatchSize+1)
	require.ErrorIs(t, err, ErrBatchTooLarge)

	// Nothing to claim: returns without touching the database.
	for name, args := range map[string]struct {
		types []string
		limit int32
	}{
		"zero limit":     {types, 0},
		"negative limit": {types, -1},
		"no types":       {nil, 1},
	} {
		evs, err := repo.ClaimPending(ctx, worker, time.Minute, args.types, args.limit)
		require.NoError(t, err, name)
		require.Empty(t, evs, name)
	}
}

func TestRepository_ReleaseBatchGuards(t *testing.T) {
	t.Parallel()
	repo := NewRepository(nil)
	ctx := context.Background()

	n, err := repo.ReleaseBatch(ctx, nil)
	require.NoError(t, err)
	require.Zero(t, n)

	_, err = repo.ReleaseBatch(ctx, make([]Lease, maxBatchSize+1))
	require.ErrorIs(t, err, ErrBatchTooLarge)

	mixed := []Lease{
		{EventID: uuid.New(), WorkerID: uuid.New(), Attempt: 1},
		{EventID: uuid.New(), WorkerID: uuid.New(), Attempt: 1},
	}
	_, err = repo.ReleaseBatch(ctx, mixed)
	require.ErrorIs(t, err, ErrLeaseWorkerMismatch)
}

func TestRepository_DeadLetterExhaustedGuards(t *testing.T) {
	t.Parallel()
	repo := NewRepository(nil)
	ctx := context.Background()

	_, err := repo.DeadLetterExhausted(ctx, maxBatchSize+1)
	require.ErrorIs(t, err, ErrBatchTooLarge)

	for _, limit := range []int32{0, -1} {
		got, err := repo.DeadLetterExhausted(ctx, limit)
		require.NoError(t, err)
		require.Empty(t, got)
	}
}

func TestRepository_DeleteGuards(t *testing.T) {
	t.Parallel()
	repo := NewRepository(nil)
	ctx := context.Background()

	deletes := map[string]func(context.Context, time.Duration, int32) (int64, error){
		"DeleteProcessed":    repo.DeleteProcessed,
		"DeleteDeadLettered": repo.DeleteDeadLettered,
	}

	for name, del := range deletes {
		for _, retention := range []time.Duration{0, -time.Hour} {
			_, err := del(ctx, retention, 1)
			require.ErrorIs(t, err, ErrRetentionInvalid, name)
		}

		_, err := del(ctx, time.Hour, maxBatchSize+1)
		require.ErrorIs(t, err, ErrBatchTooLarge, name)

		for _, limit := range []int32{0, -1} {
			n, err := del(ctx, time.Hour, limit)
			require.NoError(t, err, name)
			require.Zero(t, n, name)
		}
	}
}
