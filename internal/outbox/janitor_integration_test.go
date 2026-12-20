//go:build integration

package outbox

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestJanitor_PurgesOnlyEventsPastTheirOwnRetention verifies that retention
// applies independently to processed and dead-lettered timestamps, and leaves
// fresh, leased, or pending rows untouched regardless of created_at.
func TestJanitor_PurgesOnlyEventsPastTheirOwnRetention(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	j := e.newJanitor(t, func(c *JanitorConfig) {
		c.ProcessedRetention = time.Hour
		c.DeadLetterRetention = 3 * time.Hour
	})

	// Seed processed events straddling the 1h retention boundary.
	oldProcessed := e.seedFinished(t, "processed_at", 2*time.Hour)
	freshProcessed := e.seedFinished(t, "processed_at", 30*time.Minute)

	// Seed dead-lettered events straddling the 3h retention boundary.
	midDead := e.seedFinished(t, "dead_lettered_at", 2*time.Hour)
	oldDead := e.seedFinished(t, "dead_lettered_at", 4*time.Hour)

	// Backdate created_at to ensure retention checks finished_at, not age.
	freshDeadOldCreated := e.seedFinished(t, "dead_lettered_at", 30*time.Minute)
	e.backdateCreated(t, freshDeadOldCreated, 1000*time.Hour)

	// Seed active/unstarted rows that must never be purged by retention.
	leased := e.seed(t, 5)
	e.claimOne(t, uuid.New())
	e.backdateCreated(t, leased, 1000*time.Hour)
	pending := e.seed(t, 5)
	e.backdateCreated(t, pending, 1000*time.Hour)

	j.sweep(context.Background())

	for name, c := range map[string]struct {
		id   uuid.UUID
		keep bool
	}{
		"processed past retention":                    {oldProcessed, false},
		"processed inside retention":                  {freshProcessed, true},
		"dead-lettered past its own retention":        {oldDead, false},
		"dead-lettered inside its own retention":      {midDead, true},
		"dead-lettered recently but created long ago": {freshDeadOldCreated, true},
		"leased":  {leased, true},
		"pending": {pending, true},
	} {
		require.Equal(t, c.keep, e.exists(t, c.id), name)
	}
}

// TestJanitor_DrainsABacklogLargerThanOneBatch verifies that a single sweep
// loops past maxBatchSize until all expired finished events are removed.
func TestJanitor_DrainsABacklogLargerThanOneBatch(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	n := int(maxBatchSize)*3 + 5

	// Seed more than three full batches of expired processed and dead-lettered rows.
	e.seedFinishedBulk(t, "processed_at", 2*time.Hour, n)
	e.seedFinishedBulk(t, "dead_lettered_at", 2*time.Hour, n)
	keep := e.seedFinished(t, "processed_at", 10*time.Minute)

	e.newJanitor(t).sweep(context.Background())

	require.Equal(t, 1, e.count(t), "one sweep should clear every expired batch")
	require.True(t, e.exists(t, keep))
}

// TestJanitor_SweepsOnItsInterval verifies that a running janitor purges
// expired events automatically on its ticker without manual sweep calls.
func TestJanitor_SweepsOnItsInterval(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	e.seedFinished(t, "processed_at", 2*time.Hour)

	startJanitor(t, e.newJanitor(t))

	require.Eventually(t, func() bool { return e.countWhere("processed_at IS NOT NULL") == 0 },
		10*time.Second, 20*time.Millisecond)
}

// TestJanitor_WarnsWhenEventsAreOverdue verifies that overdue pending events
// past lagWarnThreshold emit a structured warning with event_type.
func TestJanitor_WarnsWhenEventsAreOverdue(t *testing.T) {
	logs := captureLogs(t)
	e := newEnv(t)
	e.seedDue(t, "orphan.type", lagWarnThreshold+time.Minute)

	e.newJanitor(t).sweep(context.Background())

	warns := logs.find("outbox event overdue")
	require.Len(t, warns, 1)
	require.Equal(t, slog.LevelWarn, warns[0].Level)

	typ, ok := attrValue(warns[0], "event_type")
	require.True(t, ok)
	require.Equal(t, "orphan.type", typ)
}

// TestJanitor_StaysQuietBelowTheLagThreshold verifies that pending events
// within lagWarnThreshold do not trigger overdue warnings.
func TestJanitor_StaysQuietBelowTheLagThreshold(t *testing.T) {
	logs := captureLogs(t)
	e := newEnv(t)
	e.seedDue(t, "orphan.type", lagWarnThreshold/2)

	e.newJanitor(t).sweep(context.Background())

	require.Empty(t, logs.find("outbox event overdue"))
}

// TestDelete_RespectsTheLimit verifies that DeleteProcessed and
// DeleteDeadLettered cap deletions at the requested batch limit.
func TestDelete_RespectsTheLimit(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	ctx := context.Background()
	e.seedFinishedBulk(t, "processed_at", 2*time.Hour, 5)
	e.seedFinishedBulk(t, "dead_lettered_at", 2*time.Hour, 5)

	// Delete two of five expired processed events and confirm three remain.
	n, err := e.repo.DeleteProcessed(ctx, time.Hour, 2)
	require.NoError(t, err)
	require.EqualValues(t, 2, n)
	require.Equal(t, 3, e.countWhere("processed_at IS NOT NULL"))

	// Delete two of five expired dead-lettered events and confirm three remain.
	n, err = e.repo.DeleteDeadLettered(ctx, time.Hour, 2)
	require.NoError(t, err)
	require.EqualValues(t, 2, n)
	require.Equal(t, 3, e.countWhere("dead_lettered_at IS NOT NULL"))
}
