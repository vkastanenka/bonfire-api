package outbox

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"bonfire-api/internal/supervise"
	"bonfire-api/internal/utils"
)

const (
	defaultJanitorInterval     = time.Minute
	defaultProcessedRetention  = 24 * time.Hour
	defaultDeadLetterRetention = 7 * 24 * time.Hour
	defaultJanitorBatchSize    = 500

	// maxBatchesPerSweep bounds how long one sweep can run per target, so a huge
	// backlog is drained across several ticks instead of monopolizing the table.
	maxBatchesPerSweep = 100
	// batchPause yields between full batches to spread load and WAL volume.
	batchPause = 50 * time.Millisecond
	// purgeTimeout caps a single delete statement so a hung connection cannot
	// block the janitor until shutdown.
	purgeTimeout = 10 * time.Second
	// janitorStartJitter caps the random delay before the first sweep so
	// instances started together do not sweep in lockstep.
	janitorStartJitter = 10 * time.Second

	// lagCheckTimeout caps the overdue event query.
	lagCheckTimeout = 5 * time.Second
	// lagWarnThreshold is how overdue an event must be before it is reported.
	lagWarnThreshold = 10 * time.Minute
	// lagWarnCooldown is the minimum gap between warnings while lag persists.
	lagWarnCooldown = time.Hour
)

// JanitorConfig configures retention and batching for a Janitor. Zero or
// negative values fall back to package defaults.
type JanitorConfig struct {
	// Interval is the pause between the end of one sweep and the start of the next.
	Interval time.Duration
	// ProcessedRetention is how long processed events are kept before deletion.
	ProcessedRetention time.Duration
	// DeadLetterRetention is how long dead-lettered events are kept before deletion.
	DeadLetterRetention time.Duration
	// BatchSize is the maximum number of rows deleted per statement.
	BatchSize int32
}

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
	return c
}

// purgeTarget describes one class of rows the janitor deletes by age.
type purgeTarget struct {
	kind      string
	retention time.Duration
	deleteFn  func(ctx context.Context, retention time.Duration, limit int32) (int64, error)
}

// Janitor periodically deletes processed and dead-lettered outbox events once
// they pass their retention window, and warns when due events are not being
// handled.
type Janitor struct {
	cfg     JanitorConfig
	targets []purgeTarget
	pause   time.Duration // Pause between full batches; a field so tests can shrink it.

	// oldestDue reports the most overdue claimable event; a field so tests can fake it.
	oldestDue func(ctx context.Context) (string, time.Duration, error)
	// lastLagWarn is when lag was last reported. Only the sweep goroutine uses it.
	lastLagWarn time.Time

	wg      sync.WaitGroup
	cancel  context.CancelFunc
	started atomic.Bool
}

// NewJanitor constructs a Janitor with normalized configuration.
func NewJanitor(repo *Repository, cfg JanitorConfig) *Janitor {
	cfg = cfg.withDefaults()

	return &Janitor{
		cfg: cfg,
		targets: []purgeTarget{
			{kind: "processed", retention: cfg.ProcessedRetention, deleteFn: repo.DeleteProcessedBatch},
			{kind: "dead-lettered", retention: cfg.DeadLetterRetention, deleteFn: repo.DeleteDeadLetteredBatch},
		},
		pause:     batchPause,
		oldestDue: repo.OldestDue,
	}
}

// Start launches the supervised sweep loop. It panics if called more than once.
// Call it before Stop, from a single goroutine.
func (j *Janitor) Start(ctx context.Context) {
	if !j.started.CompareAndSwap(false, true) {
		panic("outbox janitor: Start called more than once")
	}

	loopCtx, cancel := context.WithCancel(ctx)
	j.cancel = cancel

	j.wg.Add(1)
	go func() {
		defer j.wg.Done()
		supervise.Run(loopCtx, "outbox.janitor", j.run)
	}()
}

// Stop cancels the sweep loop and waits for it to exit or ctx to expire.
// Calling Stop before Start is a no-op.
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

// run sweeps after a jittered startup delay, then again Interval after each
// sweep finishes, until ctx is canceled.
func (j *Janitor) run(ctx context.Context) {
	if !utils.SleepCtx(ctx, utils.Jitter(janitorStartJitter, j.cfg.Interval)) {
		return
	}

	for {
		j.sweep(ctx)

		if !utils.SleepCtx(ctx, j.cfg.Interval) {
			return
		}
	}
}

// sweep checks for overdue events, then runs every purge target once. A failure
// in one step does not stop the others.
func (j *Janitor) sweep(ctx context.Context) {
	// Check first so a long purge does not delay the warning.
	j.checkLag(ctx)

	for _, t := range j.targets {
		if ctx.Err() != nil {
			return
		}
		j.purge(ctx, t)
	}
}

// checkLag warns when the most overdue event exceeds lagWarnThreshold, at most
// once per lagWarnCooldown. Recovery resets the cooldown, so a new incident is
// reported immediately.
func (j *Janitor) checkLag(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}

	queryCtx, cancel := context.WithTimeout(ctx, lagCheckTimeout)
	defer cancel()

	eventType, lag, err := j.oldestDue(queryCtx)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "failed to check outbox lag", "error", err)
		}
		return
	}

	if lag < lagWarnThreshold {
		j.lastLagWarn = time.Time{}
		return
	}

	if !j.lastLagWarn.IsZero() && time.Since(j.lastLagWarn) < lagWarnCooldown {
		return
	}
	j.lastLagWarn = time.Now()

	slog.WarnContext(ctx, "outbox event overdue",
		"event_type", eventType, "lag", lag.Round(time.Second))
}

// purge deletes expired rows for t in batches until a partial batch signals the
// backlog is cleared, an error occurs, ctx is canceled, or maxBatchesPerSweep
// is reached.
func (j *Janitor) purge(ctx context.Context, t purgeTarget) {
	var (
		total     int64
		saturated bool
	)

	for batch := range maxBatchesPerSweep {
		if ctx.Err() != nil {
			break
		}

		n, err := j.deleteBatch(ctx, t)
		if err != nil {
			if ctx.Err() == nil {
				slog.ErrorContext(ctx, "failed to purge outbox events",
					"kind", t.kind, "deleted_before_error", total, "error", err)
			}
			break
		}

		total += n
		if n < int64(j.cfg.BatchSize) {
			break
		}

		if batch == maxBatchesPerSweep-1 {
			saturated = true
			break
		}

		if !utils.SleepCtx(ctx, j.pause) {
			break
		}
	}

	switch {
	case saturated:
		slog.WarnContext(ctx, "outbox purge hit batch limit; backlog likely remains",
			"kind", t.kind, "count", total, "max_batches", maxBatchesPerSweep)
	case total > 0:
		slog.InfoContext(ctx, "purged outbox events", "kind", t.kind, "count", total)
	}
}

// deleteBatch runs one delete statement under purgeTimeout. The timeout derives
// from ctx, so shutdown still interrupts it.
func (j *Janitor) deleteBatch(ctx context.Context, t purgeTarget) (int64, error) {
	batchCtx, cancel := context.WithTimeout(ctx, purgeTimeout)
	defer cancel()

	return t.deleteFn(batchCtx, t.retention, j.cfg.BatchSize)
}
