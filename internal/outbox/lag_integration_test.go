//go:build integration

package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestOldestDue_NothingDue verifies that OldestDue returns empty results when
// the queue is empty or contains only finished, exhausted, future, or locked
// events.
func TestOldestDue_NothingDue(t *testing.T) {
	t.Parallel()

	e := newEnv(t)

	assertNothingDue := func() {
		t.Helper()
		typ, lag, err := e.repo.OldestDue(context.Background())
		require.NoError(t, err)
		require.Empty(t, typ)
		require.Zero(t, lag)
	}
	assertNothingDue()

	// Seed terminal and exhausted events that are overdue by timestamp alone.
	processed := e.seedDue(t, "state.processed", time.Hour)
	e.exec(t, `UPDATE outbox_events SET processed_at = now() WHERE id = $1`, processed)

	dead := e.seedDue(t, "state.dead", time.Hour)
	e.exec(t, `UPDATE outbox_events SET dead_lettered_at = now() WHERE id = $1`, dead)

	exhausted := e.seedDue(t, "state.exhausted", time.Hour)
	e.exec(t, `UPDATE outbox_events SET attempts = max_attempts WHERE id = $1`, exhausted)

	// Seed future and actively leased events that are not eligible to run.
	e.seedDue(t, "state.waiting", -time.Hour)

	e.seed(t, 5)
	e.claimOne(t, uuid.New())

	assertNothingDue()
}

// TestOldestDue_ReportsTheMostOverdueEventOfAnyType verifies that OldestDue
// selects the event with the longest lag across all event types.
func TestOldestDue_ReportsTheMostOverdueEventOfAnyType(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	e.seedDue(t, "type.a", 5*time.Minute)
	e.seedDue(t, "type.b", 20*time.Minute)
	e.seedDue(t, "type.c", time.Minute)

	typ, lag, err := e.repo.OldestDue(context.Background())

	require.NoError(t, err)
	require.Equal(t, "type.b", typ)
	require.GreaterOrEqual(t, lag, 20*time.Minute)
	require.Less(t, lag, 21*time.Minute)
}

// TestOldestDue_ExpiredLeaseCountsAsOverdue verifies that an event whose
// active lease expired is treated as overdue again.
func TestOldestDue_ExpiredLeaseCountsAsOverdue(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	id := e.seed(t, 5)
	e.claimOne(t, uuid.New())
	e.expireLease(t, id)

	typ, lag, err := e.repo.OldestDue(context.Background())

	require.NoError(t, err)
	require.Equal(t, testType, typ)
	require.GreaterOrEqual(t, lag, time.Second)
}

// TestLag_UnhandledTypeStaysPendingAndIsReported verifies that workers skip
// event types without registered handlers while keeping them visible to lag
// reporting.
func TestLag_UnhandledTypeStaysPendingAndIsReported(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	orphan := e.seedDue(t, "orphan.type", lagWarnThreshold+time.Minute)
	handled := e.seed(t, 5)

	// Register only testType so orphan.type remains unclaimed during polling.
	w := e.newWorker(t)
	w.RegisterHandler(testType, func(context.Context, []byte) error { return nil })
	startWorker(t, w)

	e.waitFor(t, handled, isProcessed)

	// Confirm the worker does not touch the unhandled event type.
	require.Never(t, func() bool {
		r, err := e.fetch(orphan)
		return err != nil || r.Attempts != 0 || r.LockedBy != nil
	}, 300*time.Millisecond, 20*time.Millisecond, "a worker must not claim a type it has no handler for")

	typ, lag, err := e.repo.OldestDue(context.Background())
	require.NoError(t, err)
	require.Equal(t, "orphan.type", typ)
	require.GreaterOrEqual(t, lag, lagWarnThreshold)
}
