package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

var (
	ErrFatal = errors.New("outbox: fatal execution error")
)

// Config configures polling, sweeping, lease renewal, execution limits, and
// timeouts for a Worker. Zero or negative values fall back to package defaults
// during construction.
type Config struct {
	// PollInterval sets how often the polling loop checks for claimable events
	// when no slot release wakeup occurs.
	PollInterval time.Duration
	// LeaseDuration sets how long a claimed event stays locked before another
	// worker can reclaim it if heartbeats stop.
	LeaseDuration time.Duration
	// HandlerTimeout caps how long a single event handler may run before its
	// context is canceled.
	HandlerTimeout time.Duration
	// Concurrency caps the number of events processed concurrently by this worker.
	Concurrency int
	// SweepInterval sets how often the sweeper dead letters events that exhausted
	// their attempts without being finalized (for example after a crash).
	SweepInterval time.Duration

	// minLeaseDuration sets the lower bound applied to LeaseDuration; tests only.
	minLeaseDuration time.Duration
}

const (
	// Default values used when Config fields are zero or negative.
	defaultPollInterval     = 5 * time.Second
	defaultLeaseDuration    = 30 * time.Second
	defaultHandlerTimeout   = 15 * time.Second
	defaultConcurrency      = 4
	defaultMinLeaseDuration = 3 * time.Second
	defaultSweepInterval    = 30 * time.Second

	// Per-operation timeouts for repository calls and shutdown grace period.
	claimTimeout    = 5 * time.Second // Max time to claim a batch of pending events.
	renewTimeout    = 2 * time.Second // Max time for a single lease heartbeat renewal.
	finalizeTimeout = 5 * time.Second // Max time to mark processed, fail, or release a lease.
	sweepTimeout    = 5 * time.Second // Max time for one exhausted event sweep batch.
	cancelGrace     = time.Second     // Grace period after task cancel before logging a stuck handler.

	// Exponential backoff bounds (with jitter applied in backoff()).
	baseBackoff = time.Second      // Initial retry delay on attempt 1.
	maxBackoff  = 15 * time.Minute // Upper cap on retry delay.

	// Supervision and sweeper tuning.
	loopRestartDelay    = time.Second     // Pause before restarting a loop that panicked.
	sweepStartJitter    = 5 * time.Second // Max random delay before the sweeper's first run.
	exhaustedSweepLimit = 100             // Max rows dead lettered per sweep batch.
)

// withDefaults returns a copy of c with zero or negative fields replaced by
// defaults and LeaseDuration clamped to at least minLeaseDuration.
func (c Config) withDefaults() Config {
	if c.minLeaseDuration <= 0 {
		c.minLeaseDuration = defaultMinLeaseDuration
	}
	if c.LeaseDuration <= 0 {
		c.LeaseDuration = defaultLeaseDuration
	}
	c.LeaseDuration = max(c.LeaseDuration, c.minLeaseDuration)

	if c.SweepInterval <= 0 {
		c.SweepInterval = defaultSweepInterval
	}
	if c.PollInterval <= 0 {
		c.PollInterval = defaultPollInterval
	}
	if c.HandlerTimeout <= 0 {
		c.HandlerTimeout = defaultHandlerTimeout
	}
	if c.Concurrency <= 0 {
		c.Concurrency = defaultConcurrency
	}
	return c
}

// Worker claims, executes, and finalizes outbox events across a pool of goroutines.
type Worker struct {
	repo *Repository // Backing store for claiming, renewing, completing, and failing events.
	cfg  Config      // Normalized configuration used across polling and execution.

	id      uuid.UUID          // Unique worker identifier used as the lease owner (locked_by) and in logs.
	sem     chan struct{}      // Counting semaphore bounding concurrent event executions to Concurrency.
	wg      sync.WaitGroup     // Tracks the polling loop, the sweeper, and all active event goroutines for graceful shutdown.
	cancel  context.CancelFunc // Cancels the worker's root loop context during Stop.
	started atomic.Bool        // Guard ensuring RegisterHandler precedes Start and Start runs once.
	wake    chan struct{}      // Buffered (size 1) signal to drain more events immediately when a slot frees.
	backlog atomic.Bool        // True when the last claim filled its batch limit, signaling more work may exist.

	handlers map[string]Handler // Registered event handlers keyed by event type.
	types    []string           // Snapshot of registered event types passed when claiming pending events.
}

// NewWorker constructs a Worker with normalized configuration and empty handler state.
func NewWorker(repo *Repository, cfg Config) *Worker {
	cfg = cfg.withDefaults()

	return &Worker{
		repo:     repo,
		cfg:      cfg,
		id:       uuid.New(),
		sem:      make(chan struct{}, cfg.Concurrency),
		wake:     make(chan struct{}, 1),
		handlers: make(map[string]Handler),
	}
}

// RegisterHandler associates handler with eventType before Start is called.
// It panics if the worker has already started or eventType is already registered.
func (w *Worker) RegisterHandler(eventType string, handler Handler) {
	if w.started.Load() {
		panic("outbox worker: RegisterHandler called after Start")
	}

	if _, exists := w.handlers[eventType]; exists {
		panic(fmt.Sprintf("outbox worker: handler for event %q is already registered", eventType))
	}

	w.handlers[eventType] = handler
}

// Start snapshots registered event types and launches the supervised polling
// and sweeper loops. It panics if no handlers are registered or if Start is
// called more than once.
func (w *Worker) Start(ctx context.Context) {
	if len(w.handlers) == 0 {
		panic("outbox worker: Start called with no handlers registered")
	}
	if !w.started.CompareAndSwap(false, true) {
		panic("outbox worker: Start called more than once")
	}

	// Freeze event types before spawning goroutines so polling reads immutable state.
	w.types = make([]string, 0, len(w.handlers))
	for t := range w.handlers {
		w.types = append(w.types, t)
	}

	loopCtx, cancel := context.WithCancel(ctx)
	w.cancel = cancel

	w.wg.Add(2)
	go w.supervise(loopCtx, "poller", w.run)
	go w.supervise(loopCtx, "sweeper", w.runSweeper)
}

// supervise runs loop until ctx is canceled, restarting it after a delay on panic.
func (w *Worker) supervise(ctx context.Context, name string, loop func(context.Context)) {
	defer w.wg.Done()

	for ctx.Err() == nil {
		if !w.runRecovered(ctx, name, loop) {
			return // loop returned normally, no restart needed
		}

		if !sleepCtx(ctx, loopRestartDelay) {
			return // canceled during the restart delay
		}
	}
}

// runRecovered runs loop and reports whether it panicked.
func (w *Worker) runRecovered(ctx context.Context, name string, loop func(context.Context)) (panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			slog.ErrorContext(ctx, "outbox loop panicked; restarting",
				"worker_id", w.id,
				"loop", name,
				"panic", r,
				"stack", string(debug.Stack()),
				"restart_in", loopRestartDelay,
			)
		}
	}()

	loop(ctx)
	return false
}

// run drains on startup, then on poll ticks and slot release wakeups until
// ctx is canceled.
func (w *Worker) run(ctx context.Context) {
	slog.InfoContext(ctx, "initializing outbox worker",
		"worker_id", w.id,
		"event_types", w.types,
	)

	w.drain(ctx)

	ticker := time.NewTicker(w.cfg.PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
		case <-w.wake:
		case <-ctx.Done():
			slog.InfoContext(ctx, "stopping outbox worker", "worker_id", w.id)
			return
		}

		w.drain(ctx)
	}
}

// runSweeper dead letters exhausted events on its own timer after a jittered
// startup delay.
func (w *Worker) runSweeper(ctx context.Context) {
	if !sleepCtx(ctx, jitter(sweepStartJitter, w.cfg.SweepInterval)) {
		return
	}

	w.deadLetterExhausted(ctx)

	ticker := time.NewTicker(w.cfg.SweepInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			w.deadLetterExhausted(ctx)
		case <-ctx.Done():
			return
		}
	}
}

// deadLetterExhausted repeatedly sweeps for exhausted events until a batch is
// partial or ctx is canceled so large backlogs clear promptly.
func (w *Worker) deadLetterExhausted(ctx context.Context) {
	for ctx.Err() == nil {
		if w.sweepOnce(ctx) < exhaustedSweepLimit {
			return
		}
	}
}

// sweepOnce dead letters up to exhaustedSweepLimit events and returns the count
// handled, or 0 on error to avoid tight retry loops.
func (w *Worker) sweepOnce(ctx context.Context) int {
	// Inherit ctx cancellation so shutdown interrupts immediately; rows are already
	// dead lettered in DB even if the response times out.
	sweepCtx, cancel := context.WithTimeout(ctx, sweepTimeout)
	defer cancel()

	events, err := w.repo.DeadLetterExhausted(sweepCtx, exhaustedSweepLimit)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "failed to dead letter exhausted outbox events", "error", err)
		}
		return 0
	}

	// Use parent ctx so logging isn't skipped if sweepCtx expires mid-loop.
	for _, e := range events {
		slog.ErrorContext(ctx, "outbox event dead lettered",
			"event_id", e.ID,
			"event_type", e.Type,
			"attempt", e.Attempts,
			"max_attempts", e.MaxAttempts,
			"age", e.Age.Round(time.Second),
			"error", e.LastError,
		)
	}

	return len(events)
}

// drain claims and dispatches pending events while capacity is available and
// batches fill available slots, stopping when idle, at capacity, or canceled.
// Must only run on the poller goroutine so semaphore sends in dispatch stay
// non blocking and backlog has a single writer.
func (w *Worker) drain(ctx context.Context) {
	for ctx.Err() == nil {
		freeSlots := cap(w.sem) - len(w.sem)
		if freeSlots <= 0 {
			// Keep backlog unchanged so releasing a slot can still wake the poller.
			return
		}

		// Capture start before claiming so lease deadlines match lock acquisition.
		claimStart := time.Now()

		events, err := w.claim(ctx, freeSlots)
		if err != nil {
			w.backlog.Store(false)
			slog.ErrorContext(ctx, "failed to claim outbox events", "error", err)
			return
		}

		if len(events) == 0 {
			w.backlog.Store(false)
			return
		}

		slog.DebugContext(ctx, "claimed outbox events", "count", len(events), "free_slots", freeSlots)

		// Return leases promptly if shutdown started during the claim query.
		if ctx.Err() != nil {
			w.releaseUnstarted(ctx, events)
			return
		}

		slotsFilled := len(events) == freeSlots
		w.backlog.Store(slotsFilled)

		w.dispatch(ctx, events, claimStart)

		// Partial batch indicates the queue is caught up for now.
		if !slotsFilled {
			return
		}
	}
}

// claim leases up to limit due events for w.types; detach from ctx cancellation
// so an in-flight claim can finish and let drain release unstarted leases.
func (w *Worker) claim(ctx context.Context, limit int) ([]*Event, error) {
	claimCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimTimeout)
	defer cancel()

	return w.repo.ClaimPending(claimCtx, w.id, w.cfg.LeaseDuration, w.types, limit)
}

// releaseUnstarted releases leases and restores attempts for claimed events that
// were not dispatched due to shutdown; on failure, leases simply expire.
func (w *Worker) releaseUnstarted(ctx context.Context, events []*Event) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
	defer cancel()

	leases := make([]Lease, len(events))
	for i, e := range events {
		leases[i] = w.leaseOf(e)
	}

	n, err := w.repo.ReleaseLeaseBatch(releaseCtx, w.id, leases)
	if err != nil {
		slog.ErrorContext(releaseCtx, "failed to release unstarted outbox events; leases will expire",
			"worker_id", w.id,
			"count", len(events),
			"error", err,
		)
		return
	}

	if lost := len(events) - int(n); lost > 0 {
		slog.WarnContext(releaseCtx, "some unstarted outbox leases were already lost",
			"worker_id", w.id,
			"requested", len(events),
			"released", n,
			"lost", lost,
		)
	}
}

// dispatch spawns a tracked goroutine per claimed event, bounded by the worker
// semaphore, and signals the run loop when a slot frees during backlog.
func (w *Worker) dispatch(ctx context.Context, events []*Event, claimStart time.Time) {
	for _, e := range events {
		// Acquire a slot before incrementing WaitGroup or spawning the goroutine.
		w.sem <- struct{}{}
		w.wg.Add(1)

		go func(e *Event) {
			defer w.wg.Done()
			defer func() {
				// Never blocks: drain sized the batch to the free slots and is the only acquirer.
				<-w.sem
				w.signalSlotFreed()
			}()
			w.executeEvent(ctx, e, claimStart)
		}(e)
	}
}

// signalSlotFreed coalesces slot-release wakeups into a buffered (size 1)
// channel while a backlog is suspected. Callers must release a semaphore slot
// first so the woken drain observes available capacity.
func (w *Worker) signalSlotFreed() {
	if !w.backlog.Load() {
		return
	}

	// Non-blocking send: a pending wakeup already covers this completion.
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// executeEvent runs the registered handler for a claimed event under a handler
// timeout and lease heartbeat, then finalizes or retries based on outcome and
// lease ownership.
func (w *Worker) executeEvent(ctx context.Context, event *Event, claimStart time.Time) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "recovered from panic during outbox event execution",
				"event_id", event.ID,
				"event_type", event.Type,
				"panic", r,
				"stack", string(debug.Stack()),
			)
			w.handleFailure(ctx, event, fmt.Errorf("panic during execution: %v", r), false)
		}
	}()

	handler, ok := w.handlers[event.Type]
	if !ok {
		slog.WarnContext(ctx, "no handler registered for outbox event type",
			"event_id", event.ID,
			"event_type", event.Type,
		)
		w.handleFailure(ctx, event, fmt.Errorf("no handler registered for event type: %s", event.Type), true)
		return
	}

	// Detach from root cancellation so in-flight handlers can finish or time out
	// cleanly during worker shutdown rather than aborting mid-side-effect.
	handlerCtx := withEventInfo(context.WithoutCancel(ctx), EventInfo{
		ID: event.ID, Type: event.Type, TraceID: event.TraceID, Attempt: event.Attempts,
	})
	timeoutCtx, cancelTimeout := context.WithTimeout(handlerCtx, w.cfg.HandlerTimeout)
	defer cancelTimeout()

	// Separate cancel cause lets the heartbeat cancel taskCtx with ErrLeaseLost
	// without confusing lease loss with HandlerTimeout expiration.
	taskCtx, cancelTask := context.WithCancelCause(timeoutCtx)
	defer cancelTask(nil)

	stopHeartbeat := w.startHeartbeat(ctx, taskCtx, w.leaseOf(event), claimStart.Add(w.cfg.LeaseDuration), cancelTask)
	defer stopHeartbeat()
	execErr := handler(taskCtx, event.Payload)
	// Stop heartbeat before finalization so lease state settles before DB updates.
	stopHeartbeat()

	leaseLost := errors.Is(context.Cause(taskCtx), ErrLeaseLost)

	switch {
	case execErr == nil:
		if leaseLost {
			slog.WarnContext(ctx, "outbox lease lost but handler succeeded; attempting to record success",
				"event_id", event.ID,
				"event_type", event.Type,
			)
		}
		w.handleSuccess(ctx, event)

	// Skip Fail when lease was lost and handler errored: another worker may already
	// own a newer attempt, and DB fencing will reject stale writes anyway.
	case leaseLost:
		slog.WarnContext(ctx, "outbox lease lost during execution; another worker may own the event",
			"event_id", event.ID,
			"event_type", event.Type,
			"error", execErr,
		)

	default:
		w.handleFailure(ctx, event, execErr, isPermanent(execErr))
	}
}

func (w *Worker) handleFailure(ctx context.Context, event *Event, execErr error, permanent bool) {
	finalizeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
	defer cancel()

	retryDelay := backoff(event.Attempts)

	deadLettered, err := w.repo.Fail(finalizeCtx, w.leaseOf(event), Failure{
		Err:        execErr,
		Permanent:  permanent,
		RetryDelay: retryDelay,
	})
	if err != nil {
		w.logFinalizeError(finalizeCtx, "failed to record outbox failure state", event, err,
			"handler_error", execErr,
		)
		return
	}

	attrs := []any{
		"event_id", event.ID,
		"event_type", event.Type,
		"attempt", event.Attempts,
		"max_attempts", event.MaxAttempts,
		"permanent", permanent,
		"error", execErr,
	}

	if deadLettered {
		slog.ErrorContext(finalizeCtx, "outbox event dead lettered", attrs...)
		return
	}

	slog.WarnContext(finalizeCtx, "outbox event failed; retry scheduled",
		append(attrs, "retry_in", retryDelay.Round(time.Millisecond))...)
}

func (w *Worker) startHeartbeat(
	ctx, taskCtx context.Context,
	lease Lease,
	leaseDeadline time.Time,
	cancelTask context.CancelCauseFunc,
) (stop func()) {
	done := make(chan struct{})
	exited := make(chan struct{})

	go func() {
		defer close(exited)

		ticker := time.NewTicker(w.heartbeatInterval())
		defer ticker.Stop()

		for {
			select {
			case <-done:
				return
			case <-taskCtx.Done():
				select {
				case <-done:
				case <-time.After(cancelGrace):
					slog.ErrorContext(ctx, "outbox handler ignored cancellation; lease renewal stopped "+
						"and the event may run again",
						"event_id", lease.EventID,
						"worker_id", w.id,
						"cause", context.Cause(taskCtx),
					)
				}
				return
			case <-ticker.C:
			}

			sentAt := time.Now()

			renewCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renewTimeout)
			err := w.repo.RenewLease(renewCtx, lease, w.cfg.LeaseDuration)
			cancel()

			switch {
			case err == nil:
				leaseDeadline = sentAt.Add(w.cfg.LeaseDuration)

			case errors.Is(err, ErrLeaseLost) || time.Now().After(leaseDeadline):
				slog.WarnContext(ctx, "outbox lease lost; cancelling task context",
					"event_id", lease.EventID,
					"worker_id", w.id,
					"error", err,
				)
				cause := err
				if !errors.Is(err, ErrLeaseLost) {
					cause = fmt.Errorf("%w: %w", ErrLeaseLost, err)
				}
				cancelTask(cause)
				return

			default:
				slog.WarnContext(ctx, "failed to renew outbox lease; will retry",
					"event_id", lease.EventID,
					"worker_id", w.id,
					"error", err,
				)
			}
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			close(done)
			<-exited
		})
	}
}

func (w *Worker) handleSuccess(ctx context.Context, event *Event) {
	finalizeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
	defer cancel()

	latency, err := w.repo.MarkProcessed(finalizeCtx, w.leaseOf(event))
	if err != nil {
		w.logFinalizeError(finalizeCtx, "failed to mark outbox event as processed", event, err)
		return
	}

	slog.InfoContext(finalizeCtx, "processed outbox event",
		"event_id", event.ID, "event_type", event.Type,
		"attempt", event.Attempts, "latency", latency.Round(time.Millisecond))
}

func (w *Worker) Stop(ctx context.Context) {
	if w.cancel == nil {
		return
	}

	w.cancel()

	done := make(chan struct{})
	go func() {
		w.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		slog.InfoContext(ctx, "outbox worker stopped", "worker_id", w.id)
	case <-ctx.Done():
		slog.WarnContext(ctx, "outbox worker shutdown timed out or was canceled",
			"worker_id", w.id,
			"error", ctx.Err(),
		)
	}
}

func (w *Worker) DrainTimeout() time.Duration {
	handlers := w.cfg.HandlerTimeout + finalizeTimeout + cancelGrace
	poller := claimTimeout + finalizeTimeout
	return max(handlers, poller)
}

func (w *Worker) leaseOf(e *Event) Lease {
	return Lease{EventID: e.ID, WorkerID: w.id, Attempt: e.Attempts}
}

// jitter returns a random duration in [0, min(maxJitter, interval)).
func jitter(maxJitter, interval time.Duration) time.Duration {
	limit := min(maxJitter, interval)
	if limit <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(limit)))
}

// sleepCtx waits for d or until ctx is canceled. It reports whether the full
// duration elapsed.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}

	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func backoff(attempts int) time.Duration {
	capped := min(baseBackoff<<min(max(attempts, 1), 30), maxBackoff)
	half := capped / 2

	return half + time.Duration(rand.Int64N(int64(half)))
}

func (w *Worker) logFinalizeError(ctx context.Context, msg string, event *Event, err error, extra ...any) {
	level := slog.LevelError
	if errors.Is(err, ErrLeaseLost) {
		level = slog.LevelWarn
	}

	attrs := append([]any{
		"event_id", event.ID,
		"event_type", event.Type,
		"worker_id", w.id,
		"error", err,
	}, extra...)

	slog.Log(ctx, level, msg, attrs...)
}

func (w *Worker) heartbeatInterval() time.Duration {
	return w.cfg.LeaseDuration / 3
}

func isPermanent(err error) bool {
	return errors.Is(err, ErrFatal) || errors.Is(err, ErrInvalidPayload)
}
