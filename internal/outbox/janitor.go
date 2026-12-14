package outbox

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Default janitor tuning.
const (
	defaultJanitorInterval     = time.Minute
	defaultProcessedRetention  = 24 * time.Hour
	defaultDeadLetterRetention = 30 * 24 * time.Hour
	defaultJanitorBatchSize    = 500
	defaultStaleThreshold      = 5 * time.Minute

	// maxBatchesPerSweep bounds one purge pass so a huge backlog of expired rows
	// can't monopolize the janitor; the next sweep continues where it left off.
	maxBatchesPerSweep = 100
)

// JanitorConfig controls retention and cleanup cadence. Zero values fall back to
// package defaults.
type JanitorConfig struct {
	// Interval is how often a cleanup sweep runs.
	Interval time.Duration
	// ProcessedRetention is how long processed events are kept.
	ProcessedRetention time.Duration
	// DeadLetterRetention is how long dead-lettered events are kept. Keep it
	// longer than ProcessedRetention so there is time to inspect and requeue.
	DeadLetterRetention time.Duration
	// BatchSize is the maximum number of rows deleted per statement.
	BatchSize int
	// StaleThreshold is the due-age beyond which a warning is logged, signalling
	// a stuck worker, a missing handler, or a backlog.
	StaleThreshold time.Duration
}

// withDefaults returns a copy of c with non-positive fields replaced by defaults.
func (c JanitorConfig) withDefaults() JanitorConfig {
	if c.Interval <= 0 {
		c.Interval = defaultJanitorInterval
	}
	if c.ProcessedRetention <= 0 {
		c.ProcessedRetention = defaultProcessedRetention
	}
	if c.DeadLetterRetention <= 0 {
		c.DeadLetterRetention = defaultDeadLetterRetention
	}
	if c.BatchSize <= 0 {
		c.BatchSize = defaultJanitorBatchSize
	}
	if c.StaleThreshold <= 0 {
		c.StaleThreshold = defaultStaleThreshold
	}
	return c
}

// Janitor periodically deletes expired processed and dead-lettered events and
// warns when due events are not being picked up. It is safe to run on every
// instance: deletes skip rows locked by a concurrent sweep.
type Janitor struct {
	repo    *Repository
	cfg     JanitorConfig
	wg      sync.WaitGroup
	cancel  context.CancelFunc
	started atomic.Bool
}

// NewJanitor constructs a Janitor backed by repo with cfg applied.
func NewJanitor(repo *Repository, cfg JanitorConfig) *Janitor {
	return &Janitor{repo: repo, cfg: cfg.withDefaults()}
}

// Start launches the background cleanup loop until ctx is canceled or Stop is
// called. It panics if called more than once.
func (j *Janitor) Start(ctx context.Context) {
	if !j.started.CompareAndSwap(false, true) {
		panic("outbox janitor: Start called more than once")
	}

	loopCtx, cancel := context.WithCancel(ctx)
	j.cancel = cancel

	j.wg.Add(1)
	go func() {
		defer j.wg.Done()

		ticker := time.NewTicker(j.cfg.Interval)
		defer ticker.Stop()

		for {
			j.sweep(loopCtx)

			select {
			case <-ticker.C:
			case <-loopCtx.Done():
				return
			}
		}
	}()
}

// Stop cancels the cleanup loop and waits for it to exit until ctx expires.
func (j *Janitor) Stop(ctx context.Context) {
	if j.cancel == nil {
		return
	}

	j.cancel()

	done := make(chan struct{})
	go func() {
		j.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-ctx.Done():
		slog.WarnContext(ctx, "outbox janitor shutdown timed out or was canceled", "error", ctx.Err())
	}
}

// sweep runs one cleanup pass and a lag check.
func (j *Janitor) sweep(ctx context.Context) {
	j.purge(ctx, "processed", j.cfg.ProcessedRetention, j.repo.DeleteProcessedBatch)
	j.purge(ctx, "dead-lettered", j.cfg.DeadLetterRetention, j.repo.DeleteDeadLetteredBatch)
	j.checkLag(ctx)
}

// purge deletes expired rows in batches until a batch comes back short.
func (j *Janitor) purge(
	ctx context.Context,
	kind string,
	retention time.Duration,
	del func(ctx context.Context, retention time.Duration, limit int) (int64, error),
) {
	var total int64

	for range maxBatchesPerSweep {
		if ctx.Err() != nil {
			break
		}

		n, err := del(ctx, retention, j.cfg.BatchSize)
		if err != nil {
			if ctx.Err() == nil {
				slog.ErrorContext(ctx, "failed to purge outbox events", "kind", kind, "error", err)
			}
			break
		}

		total += n
		if n < int64(j.cfg.BatchSize) {
			break
		}
	}

	if total > 0 {
		slog.InfoContext(ctx, "purged outbox events", "kind", kind, "count", total)
	}
}

// checkLag warns when the oldest due event has waited longer than StaleThreshold.
func (j *Janitor) checkLag(ctx context.Context) {
	lag, err := j.repo.OldestDueAge(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "failed to check outbox lag", "error", err)
		}
		return
	}

	if lag > j.cfg.StaleThreshold {
		slog.WarnContext(ctx, "outbox events are overdue; a handler may be missing or workers may be stuck",
			"oldest_due_age", lag.Round(time.Second),
			"threshold", j.cfg.StaleThreshold,
		)
	}
}
