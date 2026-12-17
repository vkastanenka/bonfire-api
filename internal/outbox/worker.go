package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"bonfire-api/internal/supervise"
	"bonfire-api/internal/util"

	"github.com/google/uuid"
)

var (
	ErrLeaseLost = errors.New("outbox: lease lost")
	ErrFatal     = errors.New("outbox: fatal execution error")
)

const (
	// Default values used when Config fields are zero or negative.
	defaultPollInterval   = 5 * time.Second
	defaultLeaseDuration  = 30 * time.Second
	defaultHandlerTimeout = 15 * time.Second
	defaultConcurrency    = 4
	defaultSweepInterval  = 30 * time.Second

	// Per-operation timeouts for repository calls and shutdown grace period.
	claimTimeout     = 5 * time.Second  // Max time to claim a batch of pending events.
	renewTimeout     = 2 * time.Second  // Max time for a single lease heartbeat renewal.
	finalizeTimeout  = 5 * time.Second  // Max time to mark processed, fail, or release a lease.
	sweepTimeout     = 5 * time.Second  // Max time for one exhausted event sweep batch.
	cancelGrace      = time.Second      // Grace period after task cancel before logging a stuck handler.
	minLeaseDuration = 10 * time.Second // Floor for LeaseDuration, keeping heartbeats well above renewTimeout.

	// Retry backoff bounds (with jitter applied in backoff()).
	baseBackoff = time.Second // Retry delay ceiling on attempt 1, doubling per attempt.
	maxBackoff  = time.Hour   // Upper cap on retry delay.

	// Sweeper tuning.
	sweepStartJitter    = 5 * time.Second // Max random delay before the sweeper's first run.
	exhaustedSweepLimit = 100             // Max rows dead lettered per sweep batch.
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

	// minLease overrides minLeaseDuration so tests can use short leases.
	minLease time.Duration
	// backoff overrides the retry delay so tests can reach exhaustion in
	// milliseconds instead of waiting out the real schedule.
	backoff func(attempt int) time.Duration
	// gateThreshold, gateBase and gateMax tune the claim gate.
	gateThreshold int
	gateBase      time.Duration
	gateMax       time.Duration
}

// withDefaults returns a copy of c with zero or negative fields replaced by
// defaults.
func (c Config) withDefaults() Config {
	if c.LeaseDuration <= 0 {
		c.LeaseDuration = defaultLeaseDuration
	}
	if c.minLease <= 0 {
		c.minLease = minLeaseDuration
	}
	if c.LeaseDuration < c.minLease {
		slog.Warn("outbox lease duration below minimum; using minimum",
			"configured", c.LeaseDuration, "minimum", c.minLease)
		c.LeaseDuration = c.minLease
	}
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
	if c.backoff == nil {
		c.backoff = backoff
	}
	if c.gateThreshold <= 0 {
		c.gateThreshold = defaultGateThreshold
	}
	if c.gateBase <= 0 {
		c.gateBase = defaultGateBase
	}
	if c.gateMax <= 0 {
		c.gateMax = defaultGateMax
	}
	return c
}

// Worker claims, executes, and finalizes outbox events across a pool of goroutines.
type Worker struct {
	repo eventStore // Backing store for claiming, renewing, completing, and failing events.
	cfg  Config     // Normalized configuration used across polling and execution.

	id      uuid.UUID          // Unique worker identifier used as the lease owner (locked_by) and in logs.
	sem     chan struct{}      // Counting semaphore bounding concurrent event executions to Concurrency.
	wg      sync.WaitGroup     // Tracks the polling loop, the sweeper, and all active event goroutines for graceful shutdown.
	cancel  context.CancelFunc // Cancels the worker's root loop context during Stop.
	started atomic.Bool        // Guard ensuring RegisterHandler precedes Start and Start runs once.
	wake    chan struct{}      // Buffered (size 1) signal to drain more events immediately when a slot frees.
	backlog atomic.Bool        // True when the last claim filled its batch limit, signaling more work may exist.
	gate    *claimGate

	// afterClaim, when set, runs after a claim returns events and before they
	// are dispatched. Tests use it to inject shutdown at that exact point.
	afterClaim func()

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
		gate:     newClaimGate(cfg.gateThreshold, cfg.gateBase, cfg.gateMax),
		handlers: make(map[string]Handler),
	}
}

// RegisterHandler associates handler with eventType before Start is called.
// It panics if the worker has already started or eventType is already registered.
// Not safe for concurrent calls; register all handlers before Start.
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
	go w.supervised(loopCtx, "outbox.poller", w.run)
	go w.supervised(loopCtx, "outbox.sweeper", w.runSweeper)
}

// Stop cancels the worker's root loop context and waits for the poller,
// sweeper, and all active event goroutines to finish until ctx expires or is
// canceled. Calling Stop before Start is a no-op.
func (w *Worker) Stop(ctx context.Context) {
	// Guard against stopping a worker that was never started.
	if w.cancel == nil {
		return
	}

	// Signal the poller, sweeper, and heartbeat loops to stop starting new work.
	w.cancel()

	// Wait on w.wg in a separate goroutine so ctx.Done() can still unblock Stop
	// if shutdown exceeds the caller's deadline.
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

// DrainTimeout returns a recommended shutdown budget covering in-flight event
// handlers (plus finalization and cancellation grace) or an in-flight claim
// followed by releasing unstarted leases, whichever is longer.
func (w *Worker) DrainTimeout() time.Duration {
	handlers := w.cfg.HandlerTimeout + finalizeTimeout + cancelGrace
	poller := claimTimeout + finalizeTimeout
	return max(handlers, poller)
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

// drain claims and dispatches pending events while capacity is available and
// batches fill available slots, stopping when idle, at capacity, or canceled.
// Must only run on the poller goroutine so semaphore sends in dispatch stay
// non blocking and backlog has a single writer.
//
// Known limit: claimed events are leased before they are dispatched. If this
// goroutine ever panicked between the two (nothing in the current code path is
// expected to), the supervisor restarts the poller, but the claimed events stay
// leased until their lease lapses and then cost one attempt each. Refunding them
// would need a recover path that releases only the not-yet-dispatched events;
// that complexity is not worth one attempt out of max_attempts for a bug-only
// scenario.
func (w *Worker) drain(ctx context.Context) {
	for ctx.Err() == nil {
		paused, probe := w.gate.check()
		if paused {
			return
		}
		// Half open: one probe at a time, and only once nothing else is in
		// flight, so its outcome is not mixed with older events' results.
		if probe && len(w.sem) > 0 {
			return
		}

		// Safe because drain runs solely on the poller goroutine; len(w.sem) only
		// shrinks asynchronously as event goroutines release their slots.
		freeSlots := cap(w.sem) - len(w.sem)
		if freeSlots <= 0 {
			// Keep backlog unchanged so releasing a slot can still wake the poller.
			return
		}
		if probe {
			freeSlots = 1
		}

		// Capture start before claiming so lease deadlines match lock acquisition.
		claimStart := time.Now()

		events, err := w.claim(ctx, int32(freeSlots))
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

		if w.afterClaim != nil {
			w.afterClaim()
		}

		// Return leases promptly if shutdown started during the claim query.
		if ctx.Err() != nil {
			w.releaseUnstarted(ctx, events)
			return
		}

		// A full batch hints that more due rows may exist beyond freeSlots, enabling
		// slot-release wakeups in signalSlotFreed.
		slotsFilled := len(events) == freeSlots
		w.backlog.Store(slotsFilled && !probe)

		w.dispatch(ctx, events, claimStart)

		// A probe is a single event: wait for its outcome before claiming more.
		if probe || !slotsFilled {
			return
		}
	}
}

// claim leases up to limit due events for w.types; detach from ctx cancellation
// so an in-flight claim can finish and let drain release unstarted leases.
func (w *Worker) claim(ctx context.Context, limit int32) ([]*Event, error) {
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

// dispatch spawns a tracked goroutine per claimed event, bounded by the worker
// semaphore, and signals the run loop when a slot frees during backlog.
func (w *Worker) dispatch(ctx context.Context, events []*Event, claimStart time.Time) {
	for _, e := range events {
		// Acquire the semaphore slot before WaitGroup.Add so Stop cannot observe an
		// empty WaitGroup while a task is still waiting for capacity.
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

// executeEvent runs the registered handler for a claimed event under a handler
// timeout and lease heartbeat, then finalizes or retries based on outcome and
// lease ownership.
func (w *Worker) executeEvent(ctx context.Context, event *Event, claimStart time.Time) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "recovered from panic during outbox event execution",
				"event_id", event.ID,
				"event_type", event.Type,
				traceAttr(event.TraceID),
				"panic", r,
				"stack", string(debug.Stack()),
			)
			w.handleFailure(ctx, event, fmt.Errorf("panic during execution: %v", r), false)
		}
	}()

	// Defensive guard: ClaimPending filters by w.types (the handler map's keys),
	// so this should be unreachable. It is permanent because retrying cannot
	// make a handler appear.
	handler, ok := w.handlers[event.Type]
	if !ok {
		slog.WarnContext(ctx, "no handler registered for outbox event type",
			"event_id", event.ID,
			"event_type", event.Type,
			traceAttr(event.TraceID),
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
	// without confusing lease loss with HandlerTimeout expiration. Clearing with nil
	// on exit keeps the cause clean on normal completion.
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
				traceAttr(event.TraceID),
			)
		}
		w.handleSuccess(ctx, event)

	// Skip Fail when lease was lost and handler errored: another worker may already
	// own a newer attempt, and DB fencing will reject stale writes anyway.
	case leaseLost:
		slog.WarnContext(ctx, "outbox lease lost during execution; another worker may own the event",
			"event_id", event.ID,
			"event_type", event.Type,
			traceAttr(event.TraceID),
			"error", execErr,
		)

	default:
		w.handleFailure(ctx, event, execErr, isPermanent(execErr))
	}
}

// startHeartbeat spawns a background goroutine that periodically extends the
// event lease while the handler runs, and cancels taskCtx with ErrLeaseLost if
// the lease is lost or expires. It returns an idempotent stop function that
// signals termination and waits for the goroutine to exit so no renewal runs
// after handler completion.
func (w *Worker) startHeartbeat(
	ctx, taskCtx context.Context,
	lease Lease,
	leaseDeadline time.Time,
	cancelTask context.CancelCauseFunc,
) (stop func()) {
	// done requests shutdown of the heartbeat goroutine; exited signals that the
	// goroutine has completely torn down its ticker and returned.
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
				// Task cancellation already happened (handler timeout, or
				// lease loss). Give the handler cancelGrace to unwind; if it still hasn't
				// exited by then, log an error because lease renewal stops here and
				// another worker may reclaim and re-run the event.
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

			// Capture timestamp before the network/DB round-trip so the new deadline
			// reflects when the renewal request was issued.
			sentAt := time.Now()

			// Detach from root ctx cancellation so an in-flight heartbeat is not
			// aborted by shutdown before renewTimeout elapses.
			renewCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renewTimeout)
			err := w.repo.RenewLease(renewCtx, lease, w.cfg.LeaseDuration)
			cancel()
			w.noteStore(ctx, err)

			switch {
			case err == nil:
				leaseDeadline = sentAt.Add(w.cfg.LeaseDuration)

			case errors.Is(err, ErrLeaseLost) || time.Now().After(leaseDeadline):
				// Either the DB confirmed another worker reclaimed the lease (or no longer
				// owns this attempt) or wall-clock time passed the last known deadline.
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
				// Transient renewal failure (e.g., brief DB blip) while still inside
				// leaseDeadline: keep looping and retry on the next heartbeat tick.
				slog.WarnContext(ctx, "failed to renew outbox lease; will retry",
					"event_id", lease.EventID,
					"worker_id", w.id,
					"error", err,
				)
			}
		}
	}()

	// Guard stop with sync.Once so calling stop() in both executeEvent and defer
	// is safe and always waits until the background goroutine has exited.
	var once sync.Once
	return func() {
		once.Do(func() {
			close(done)
			<-exited
		})
	}
}

// handleSuccess marks a completed event as processed in the outbox store and
// logs its end-to-end processing latency. It detaches from root cancellation
// so shutdown does not abort recording completion for a handler that already
// finished.
func (w *Worker) handleSuccess(ctx context.Context, event *Event) {
	// Detach from ctx with finalizeTimeout so an already-finished handler still
	// persists its processed state during worker shutdown.
	finalizeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
	defer cancel()

	// Fence the completion update by event ID, worker ID, and attempt so a
	// stale worker whose lease was lost and reclaimed cannot overwrite newer state.
	latency, err := w.repo.MarkProcessed(finalizeCtx, w.leaseOf(event))
	w.noteStore(finalizeCtx, err)
	if err != nil {
		w.logFinalizeError(finalizeCtx, "failed to mark outbox event as processed", event, err)
		return
	}

	slog.InfoContext(finalizeCtx, "processed outbox event",
		"event_id", event.ID, "event_type", event.Type,
		traceAttr(event.TraceID),
		"attempt", event.Attempts, "latency", latency.Round(time.Millisecond))
}

// handleFailure records a failed handler attempt and releases the event lease.
// It uses a detached context with finalizeTimeout so shutdown cancellation does not
// abort persisting failure or dead-letter state. Permanent errors or exhausted
// attempts transition the row to dead-lettered; transient errors schedule a
// jittered backoff retry.
func (w *Worker) handleFailure(ctx context.Context, event *Event, execErr error, permanent bool) {
	finalizeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
	defer cancel()

	retryDelay := w.cfg.backoff(int(event.Attempts))

	// Fence the update by event ID, worker ID, and attempt number so stale workers
	// that lost their lease cannot overwrite newer state.
	deadLettered, err := w.repo.Fail(finalizeCtx, w.leaseOf(event), Failure{
		Err:        execErr,
		Permanent:  permanent,
		RetryDelay: retryDelay,
	})
	w.noteStore(finalizeCtx, err)
	if err != nil {
		w.logFinalizeError(finalizeCtx, "failed to record outbox failure state", event, err,
			"handler_error", execErr,
		)
		return
	}

	attrs := []any{
		"event_id", event.ID,
		"event_type", event.Type,
		traceAttr(event.TraceID),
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

// runSweeper dead letters exhausted events on its own timer after a jittered
// startup delay.
func (w *Worker) runSweeper(ctx context.Context) {
	if !util.SleepCtx(ctx, util.Jitter(sweepStartJitter, w.cfg.SweepInterval)) {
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
			traceAttr(e.TraceID),
			"attempt", e.Attempts,
			"max_attempts", e.MaxAttempts,
			"age", e.Age.Round(time.Second),
			"error", e.LastError,
		)
	}

	return len(events)
}

// noteStore feeds the outcome of a database write into the claim gate.
// ErrLeaseLost is neutral: the database answered, the event simply moved on.
func (w *Worker) noteStore(ctx context.Context, err error) {
	switch {
	case err == nil:
		w.gate.success()
	case errors.Is(err, ErrLeaseLost):
	default:
		if tripped, pause, n := w.gate.failure(); tripped {
			slog.WarnContext(ctx, "outbox worker paused claiming after repeated database failures",
				"worker_id", w.id, "consecutive_failures", n,
				"pause", pause.Round(time.Millisecond), "error", err)
		}
	}
}

// supervised runs loop under supervise and releases the worker's WaitGroup
// slot when the loop exits for good.
func (w *Worker) supervised(ctx context.Context, name string, loop func(context.Context)) {
	defer w.wg.Done()
	supervise.Run(ctx, name, loop, "worker_id", w.id)
}

// leaseOf constructs a Lease token identifying the current ownership fencing
// tuple (event ID, worker ID, and attempt number) for event.
func (w *Worker) leaseOf(e *Event) Lease {
	return Lease{EventID: e.ID, WorkerID: w.id, Attempt: e.Attempts}
}

// heartbeatInterval returns how frequently lease renewals are attempted while an
// event handler is executing.
func (w *Worker) heartbeatInterval() time.Duration {
	return w.cfg.LeaseDuration / 3
}

// backoff computes a retry delay using capped exponential backoff: the
// pre-jitter delay is baseBackoff on attempt 1, doubling per attempt up to
// maxBackoff, with half-jitter in [capped/2, capped).
func backoff(attempts int) time.Duration {
	return util.Backoff(attempts, baseBackoff, maxBackoff)
}

// isPermanent reports whether err represents a non-retriable execution failure
// that should immediately dead-letter the event.
func isPermanent(err error) bool {
	return errors.Is(err, ErrFatal) || errors.Is(err, ErrInvalidHandlerPayload)
}

// traceAttr returns a structured "trace_id" attribute when traceID is non-nil
// and non-empty, or an empty slog.Attr so callers can omit absent trace IDs.
func traceAttr(traceID *string) slog.Attr {
	val := util.FromPtr(traceID)
	if val == "" {
		return slog.Attr{} // slog omits empty attributes automatically
	}
	return slog.String("trace_id", val)
}

// logFinalizeError logs a failure while persisting completion, retry, or
// dead-letter state, downgrading severity to Warn when the lease was lost.
func (w *Worker) logFinalizeError(ctx context.Context, msg string, event *Event, err error, extra ...any) {
	level := slog.LevelError
	if errors.Is(err, ErrLeaseLost) {
		level = slog.LevelWarn
	}

	attrs := append([]any{
		"event_id", event.ID,
		"event_type", event.Type,
		traceAttr(event.TraceID),
		"worker_id", w.id,
		"error", err,
	}, extra...)

	slog.Log(ctx, level, msg, attrs...)
}
