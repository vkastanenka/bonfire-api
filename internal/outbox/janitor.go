package outbox

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultJanitorInterval     = time.Minute
	defaultProcessedRetention  = 24 * time.Hour
	defaultDeadLetterRetention = 30 * 24 * time.Hour
	defaultJanitorBatchSize    = 500
	defaultStaleThreshold      = 5 * time.Minute
	maxBatchesPerSweep         = 100
)

type JanitorConfig struct {
	Interval            time.Duration
	ProcessedRetention  time.Duration
	DeadLetterRetention time.Duration
	BatchSize           int
	StaleThreshold      time.Duration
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
	if c.StaleThreshold <= 0 {
		c.StaleThreshold = defaultStaleThreshold
	}
	return c
}

type Janitor struct {
	repo    *Repository
	cfg     JanitorConfig
	wg      sync.WaitGroup
	cancel  context.CancelFunc
	started atomic.Bool
}

func NewJanitor(repo *Repository, cfg JanitorConfig) *Janitor {
	return &Janitor{repo: repo, cfg: cfg.withDefaults()}
}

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

// TODO: Dead-letter backlog: add CountDeadLettered(ctx, "") to the janitor sweep and log the total at Warn when it's above zero.
// That gives you a periodic reminder with no new infrastructure.

func (j *Janitor) sweep(ctx context.Context) {
	j.purge(ctx, "processed", j.cfg.ProcessedRetention, j.repo.DeleteProcessedBatch)
	j.purge(ctx, "dead-lettered", j.cfg.DeadLetterRetention, j.repo.DeleteDeadLetteredBatch)
	j.checkLag(ctx)
}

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
