//go:build integration

package outbox

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestEnqueue_RollsBackWithTransaction verifies that an outbox event created
// inside a transaction is discarded when the transaction aborts.
func TestEnqueue_RollsBackWithTransaction(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	errAbort := errors.New("abort")

	// Insert inside a transaction, then force a rollback by returning an error.
	err := e.store.ExecTx(context.Background(), func(ctx context.Context) error {
		require.NoError(t, e.repo.Create(ctx, mustNew(t)))
		return errAbort
	})

	require.ErrorIs(t, err, errAbort)
	require.Zero(t, e.count(t))
}

// TestEnqueue_CommitsWithTransaction verifies that an outbox event created
// inside a transaction persists once the transaction commits.
func TestEnqueue_CommitsWithTransaction(t *testing.T) {
	t.Parallel()

	e := newEnv(t)

	// Commit the transaction and confirm the event is visible outside it.
	err := e.store.ExecTx(context.Background(), func(ctx context.Context) error {
		return e.repo.Create(ctx, mustNew(t))
	})

	require.NoError(t, err)
	require.Equal(t, 1, e.count(t))
}

// TestEnqueueBatch_RollsBackWithTransaction verifies that a batch insert is
// rolled back as a unit when the surrounding transaction aborts.
func TestEnqueueBatch_RollsBackWithTransaction(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	errAbort := errors.New("abort")

	// Insert multiple events in one transaction, then abort before commit.
	err := e.store.ExecTx(context.Background(), func(ctx context.Context) error {
		require.NoError(t, e.repo.CreateBatch(ctx, []*NewEvent{mustNew(t), mustNew(t)}))
		return errAbort
	})

	require.ErrorIs(t, err, errAbort)
	require.Zero(t, e.count(t))
}

// TestEnqueueBatch_AllOrNothing verifies that an invalid event in a batch
// rejects the entire batch without leaving partial rows behind.
func TestEnqueueBatch_AllOrNothing(t *testing.T) {
	t.Parallel()

	e := newEnv(t)

	// MaxAttempts <= 0 violates event validation and should fail the batch.
	bad := &NewEvent{Type: testType, Payload: rawPayload(`{"k":1}`), MaxAttempts: 0}

	err := e.repo.CreateBatch(context.Background(), []*NewEvent{mustNew(t), bad})

	require.Error(t, err)
	require.Zero(t, e.count(t))
}
