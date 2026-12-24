package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultJanitorInterval     = 5 * time.Minute
	defaultProcessedRetention  = 24 * time.Hour
	defaultDeadLetterRetention = 7 * 24 * time.Hour

	janitorQueryTimeout = 5 * time.Second
	lagWarnThreshold    = 5 * time.Minute
)

// JanitorConfig configures a Janitor. A zero field takes its default.
type JanitorConfig struct {
	Interval            time.Duration // how often to check lag and purge; default 5m
	ProcessedRetention  time.Duration // how long processed events are kept; default 24h
	DeadLetterRetention time.Duration // how long dead lettered events are kept; default 7d
}

// withDefaults returns a copy of c with zero fields set to their defaults, or
// ErrConfigInvalid if any value is negative.
func (c JanitorConfig) withDefaults() (JanitorConfig, error) {
	if c.Interval < 0 || c.ProcessedRetention < 0 || c.DeadLetterRetention < 0 {
		return c, fmt.Errorf("%w: values must not be negative", ErrConfigInvalid)
	}

	if c.Interval == 0 {
		c.Interval = defaultJanitorInterval
	}
	if c.ProcessedRetention == 0 {
		c.ProcessedRetention = defaultProcessedRetention
	}
	if c.DeadLetterRetention == 0 {
		c.DeadLetterRetention = defaultDeadLetterRetention
	}

	return c, nil
}

// Janitor deletes processed and dead lettered events once they pass their
// retention, and warns when due events are not being handled.
type Janitor struct {
	repo *Repository
	cfg  JanitorConfig

	wg      sync.WaitGroup     // the sweep loop
	cancel  context.CancelFunc // stops the sweep loop
	started atomic.Bool        // set by Start; rejects a second Start
}

// NewJanitor constructs a Janitor. It returns ErrConfigInvalid if cfg is invalid.
func NewJanitor(repo *Repository, cfg JanitorConfig) (*Janitor, error) {
	cfg, err := cfg.withDefaults()
	if err != nil {
		return nil, err
	}

	return &Janitor{repo: repo, cfg: cfg}, nil
}

// Start launches the sweep loop. It panics if called more than once.
func (j *Janitor) Start(ctx context.Context) {
	if !j.started.CompareAndSwap(false, true) {
		panic("outbox janitor: Start called more than once")
	}

	loopCtx, cancel := context.WithCancel(ctx)
	j.cancel = cancel

	j.wg.Add(1)
	go func() { defer j.wg.Done(); j.run(loopCtx) }()
}

// Stop stops the sweep loop and waits for it to exit, until ctx expires.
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
		slog.WarnContext(ctx, "outbox janitor shutdown timed out", "error", ctx.Err())
	}
}

// run sweeps every Interval until ctx is canceled.
func (j *Janitor) run(ctx context.Context) {
	ticker := time.NewTicker(j.cfg.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			j.sweep(ctx)
		case <-ctx.Done():
			return
		}
	}
}

// sweep checks for overdue events, then purges.
func (j *Janitor) sweep(ctx context.Context) {
	j.checkLag(ctx)
	j.purge(ctx, "processed", j.cfg.ProcessedRetention, j.repo.DeleteProcessed)
	j.purge(ctx, "dead lettered", j.cfg.DeadLetterRetention, j.repo.DeleteDeadLettered)
}

// checkLag warns when the most overdue claimable event is at least
// lagWarnThreshold late.
func (j *Janitor) checkLag(ctx context.Context) {
	queryCtx, cancel := context.WithTimeout(ctx, janitorQueryTimeout)
	defer cancel()

	eventType, lag, err := j.repo.OldestDue(queryCtx)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "failed to check outbox lag", "error", err)
		}
		return
	}

	if lag >= lagWarnThreshold {
		slog.WarnContext(ctx, "outbox event overdue",
			"event_type", eventType, "lag", lag.Round(time.Second))
	}
}

// purge deletes expired events in batches until a partial batch shows the
// backlog is cleared, an error occurs, or ctx is canceled.
func (j *Janitor) purge(
	ctx context.Context,
	kind string,
	retention time.Duration,
	del func(ctx context.Context, retention time.Duration, limit int32) (int64, error),
) {
	var total int64

	for ctx.Err() == nil {
		delCtx, cancel := context.WithTimeout(ctx, janitorQueryTimeout)
		n, err := del(delCtx, retention, maxBatchSize)
		cancel()

		if err != nil {
			if ctx.Err() == nil {
				slog.ErrorContext(ctx, "failed to purge outbox events",
					"kind", kind, "deleted", total, "error", err)
			}
			break
		}

		total += n
		if n < int64(maxBatchSize) {
			break
		}
	}

	if total > 0 {
		slog.InfoContext(ctx, "purged outbox events", "kind", kind, "count", total)
	}
}
