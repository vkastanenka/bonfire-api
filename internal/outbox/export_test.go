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

// ConfigWithMinLease lowers the lease floor so tests can use sub-second leases.
func ConfigWithMinLease(c Config, d time.Duration) Config { c.minLease = d; return c }

// ConfigWithBackoff replaces the retry delay function.
func ConfigWithBackoff(c Config, fn func(attempt int) time.Duration) Config {
	c.backoff = fn
	return c
}

// SetAfterClaim installs the post-claim hook. Call it before Start.
func (w *Worker) SetAfterClaim(fn func()) { w.afterClaim = fn }

// NewWorkerWithStore builds a Worker on any implementation of the worker's
// store interface, so tests can inject database faults.
func NewWorkerWithStore(s eventStore, cfg Config) *Worker {
	w := NewWorker(nil, cfg)
	w.repo = s
	return w
}

// ConfigWithGate overrides the claim gate's tuning so tests can use short pauses.
func ConfigWithGate(c Config, threshold int, base, maxPause time.Duration) Config {
	c.gateThreshold, c.gateBase, c.gateMax = threshold, base, maxPause
	return c
}
