//go:build integration

package outbox

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEnqueue_RollsBackWithTransaction(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	errAbort := errors.New("abort")

	err := e.store.ExecTx(context.Background(), func(ctx context.Context) error {
		require.NoError(t, e.repo.Create(ctx, mustNew(t)))
		return errAbort
	})

	require.ErrorIs(t, err, errAbort)
	require.Zero(t, e.count(t))
}

func TestEnqueue_CommitsWithTransaction(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	err := e.store.ExecTx(context.Background(), func(ctx context.Context) error {
		return e.repo.Create(ctx, mustNew(t))
	})

	require.NoError(t, err)
	require.Equal(t, 1, e.count(t))
}

func TestEnqueueBatch_RollsBackWithTransaction(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	errAbort := errors.New("abort")

	err := e.store.ExecTx(context.Background(), func(ctx context.Context) error {
		require.NoError(t, e.repo.CreateBatch(ctx, []*NewEvent{mustNew(t), mustNew(t)}))
		return errAbort
	})

	require.ErrorIs(t, err, errAbort)
	require.Zero(t, e.count(t))
}

func TestEnqueueBatch_AllOrNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	bad := &NewEvent{Type: testType, Payload: rawPayload(`{"k":1}`), MaxAttempts: 0}

	err := e.repo.CreateBatch(context.Background(), []*NewEvent{mustNew(t), bad})

	require.Error(t, err)
	require.Zero(t, e.count(t))
}
