package outbox

import (
	"context"
	"time"
)

// Sweep runs one janitor pass synchronously.
func (j *Janitor) Sweep(ctx context.Context) { j.sweep(ctx) }

// SetPause overrides the pause between full purge batches.
func (j *Janitor) SetPause(d time.Duration) { j.pause = d }

// SetOldestDue replaces the overdue-event query, so tests can fake lag.
func (j *Janitor) SetOldestDue(fn func(ctx context.Context) (string, time.Duration, error)) {
	j.oldestDue = fn
}
