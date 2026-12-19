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

const (
	defaultPollInterval   = 5 * time.Second
	defaultLeaseDuration  = 30 * time.Second
	defaultHandlerTimeout = 15 * time.Second
	defaultConcurrency    = 2
	defaultSweepInterval  = 30 * time.Second

	claimTimeout    = 5 * time.Second
	finalizeTimeout = 5 * time.Second
	sweepTimeout    = 5 * time.Second

	baseBackoff = time.Second
	maxBackoff  = time.Hour

	exhaustedSweepLimit = 10
)

// Config configures a Worker. A zero field takes its default.
type Config struct {
	PollInterval   time.Duration // how often to look for due events when no slot has freed
	LeaseDuration  time.Duration // how long a claim holds an event before it can be reclaimed; at least HandlerTimeout + finalizeTimeout
	HandlerTimeout time.Duration // per-handler context deadline
	Concurrency    int           // max concurrent handlers, 1 to maxClaimLimit
	SweepInterval  time.Duration // how often exhausted events are dead lettered

	backoff func(attempt int) time.Duration // backoff overrides the retry delay.
}

// withDefaults returns a copy of c with zero fields set to their defaults, or
// ErrConfigInvalid if any value is negative, out of range, or inconsistent.
func (c Config) withDefaults() (Config, error) {
	if c.PollInterval < 0 || c.LeaseDuration < 0 || c.HandlerTimeout < 0 ||
		c.SweepInterval < 0 || c.Concurrency < 0 {
		return c, fmt.Errorf("%w: values must not be negative", ErrConfigInvalid)
	}

	if c.PollInterval == 0 {
		c.PollInterval = defaultPollInterval
	}
	if c.LeaseDuration == 0 {
		c.LeaseDuration = defaultLeaseDuration
	}
	if c.HandlerTimeout == 0 {
		c.HandlerTimeout = defaultHandlerTimeout
	}
	if c.Concurrency == 0 {
		c.Concurrency = defaultConcurrency
	}
	if c.SweepInterval == 0 {
		c.SweepInterval = defaultSweepInterval
	}
	if c.backoff == nil {
		c.backoff = backoff
	}

	if c.Concurrency > int(maxBatchSize) {
		return c, fmt.Errorf("%w: Concurrency must be between 1 and %d, got %d",
			ErrConfigInvalid, maxBatchSize, c.Concurrency)
	}

	// A handler that honors its context must be able to finish and record its
	// result before the lease can lapse.
	if need := c.HandlerTimeout + finalizeTimeout; c.LeaseDuration < need {
		return c, fmt.Errorf("%w: LeaseDuration (%s) must be at least HandlerTimeout + %s (%s)",
			ErrConfigInvalid, c.LeaseDuration, finalizeTimeout, need)
	}

	return c, nil
}

// Worker claims, executes, and finalizes outbox events.
type Worker struct {
	repo *Repository
	cfg  Config

	id      uuid.UUID          // lease owner (locked_by)
	sem     chan struct{}      // bounds concurrent handlers to cfg.Concurrency
	wake    chan struct{}      // size-1 signal sent when a slot frees
	wg      sync.WaitGroup     // poller, sweeper, and in-flight handlers
	cancel  context.CancelFunc // stops the poller and sweeper
	started atomic.Bool

	// afterClaim, when set, runs after a claim returns events and before they
	// are dispatched. Tests use it to inject shutdown at that exact point.
	afterClaim func()

	handlers map[string]Handler
	types    []string
}

// NewWorker constructs a Worker. It returns ErrConfigInvalid if cfg is invalid.
func NewWorker(repo *Repository, cfg Config) (*Worker, error) {
	cfg, err := cfg.withDefaults()
	if err != nil {
		return nil, err
	}

	return &Worker{
		repo:     repo,
		cfg:      cfg,
		id:       uuid.New(),
		sem:      make(chan struct{}, cfg.Concurrency),
		wake:     make(chan struct{}, 1),
		handlers: make(map[string]Handler),
	}, nil
}

// RegisterHandler associates handler with eventType. It panics if the worker
// has started or eventType is already registered.
func (w *Worker) RegisterHandler(eventType string, handler Handler) {
	if w.started.Load() {
		panic("outbox worker: RegisterHandler called after Start")
	}
	if _, exists := w.handlers[eventType]; exists {
		panic(fmt.Sprintf("outbox worker: handler for event %q is already registered", eventType))
	}

	w.handlers[eventType] = handler
}

// Start freezes the registered event types and launches the poller
// and sweeper. It panics if no handlers are registered or if called twice.
func (w *Worker) Start(ctx context.Context) {
	if len(w.handlers) == 0 {
		panic("outbox worker: Start called with no handlers registered")
	}
	if !w.started.CompareAndSwap(false, true) {
		panic("outbox worker: Start called more than once")
	}

	w.types = make([]string, 0, len(w.handlers))
	for t := range w.handlers {
		w.types = append(w.types, t)
	}

	loopCtx, cancel := context.WithCancel(ctx)
	w.cancel = cancel

	w.wg.Add(2)
	go func() { defer w.wg.Done(); w.run(loopCtx) }()
	go func() { defer w.wg.Done(); w.runSweeper(loopCtx) }()
}

// Stop stops claiming and waits for in-flight handlers to finish and record
// their results, until ctx expires.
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
		slog.WarnContext(ctx, "outbox worker shutdown timed out",
			"worker_id", w.id, "error", ctx.Err())
	}
}

// DrainTimeout returns the recommended Stop budget.
func (w *Worker) DrainTimeout() time.Duration {
	return max(w.cfg.HandlerTimeout+finalizeTimeout, claimTimeout+finalizeTimeout)
}

// run claims immediately, then again on every poll tick and every slot release,
// until ctx is canceled.
func (w *Worker) run(ctx context.Context) {
	slog.InfoContext(ctx, "starting outbox worker",
		"worker_id", w.id, "event_types", w.types)

	ticker := time.NewTicker(w.cfg.PollInterval)
	defer ticker.Stop()

	for {
		w.drain(ctx)

		select {
		case <-ticker.C:
		case <-w.wake:
		case <-ctx.Done():
			return
		}
	}
}

// drain claims as many due events as there are free slots and dispatches them.
func (w *Worker) drain(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}

	free := cap(w.sem) - len(w.sem)
	if free == 0 {
		return
	}

	events, err := w.claim(ctx, int32(free))
	if err != nil {
		slog.ErrorContext(ctx, "failed to claim outbox events", "error", err)
		return
	}
	if len(events) == 0 {
		return
	}

	if w.afterClaim != nil {
		w.afterClaim()
	}

	// Shutdown began during the claim: hand the leases back instead of starting.
	if ctx.Err() != nil {
		w.releaseUnstarted(ctx, events)
		return
	}

	w.dispatch(ctx, events)
}

// claim leases up to limit due events for the registered types.
func (w *Worker) claim(ctx context.Context, limit int32) ([]*Event, error) {
	claimCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimTimeout)
	defer cancel()

	return w.repo.ClaimPending(claimCtx, w.id, w.cfg.LeaseDuration, w.types, limit)
}

// releaseUnstarted returns claimed but never started events and refunds their
// attempts.
func (w *Worker) releaseUnstarted(ctx context.Context, events []*Event) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
	defer cancel()

	leases := make([]Lease, len(events))
	for i, e := range events {
		leases[i] = w.leaseOf(e)
	}

	n, err := w.repo.ReleaseBatch(releaseCtx, leases)
	if err != nil {
		slog.ErrorContext(releaseCtx, "failed to release unstarted outbox events; leases will expire",
			"worker_id", w.id, "count", len(events), "error", err)
		return
	}

	if lost := len(events) - int(n); lost > 0 {
		slog.WarnContext(releaseCtx, "some unstarted outbox leases were already lost",
			"worker_id", w.id, "requested", len(events), "released", n, "lost", lost)
	}
}

// dispatch runs each claimed event.
func (w *Worker) dispatch(ctx context.Context, events []*Event) {
	for _, e := range events {
		w.sem <- struct{}{}
		w.wg.Add(1)

		go func(e *Event) {
			defer w.wg.Done()
			defer func() {
				<-w.sem
				select {
				case w.wake <- struct{}{}:
				default:
				}
			}()
			w.executeEvent(ctx, e)
		}(e)
	}
}

// executeEvent runs the handler for a claimed event, then records the result.
func (w *Worker) executeEvent(ctx context.Context, e *Event) {
	log := w.eventLogger(e)

	defer func() {
		if r := recover(); r != nil {
			log.ErrorContext(ctx, "outbox handler panicked",
				"panic", r, "stack", string(debug.Stack()))
			w.fail(ctx, log, e, fmt.Errorf("panic during execution: %v", r), false)
		}
	}()

	handler := w.handlers[e.Type]

	handlerCtx := withEventInfo(context.WithoutCancel(ctx), EventInfo{
		ID: e.ID, Type: e.Type, TraceID: e.TraceID, Attempt: e.Attempts,
	})
	handlerCtx, cancel := context.WithTimeout(handlerCtx, w.cfg.HandlerTimeout)
	defer cancel()

	if err := handler(handlerCtx, e.Payload); err != nil {
		w.fail(ctx, log, e, err, isPermanent(err))
		return
	}

	w.succeed(ctx, log, e)
}

// succeed marks the event processed.
func (w *Worker) succeed(ctx context.Context, log *slog.Logger, e *Event) {
	finalizeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
	defer cancel()

	latency, err := w.repo.MarkProcessed(finalizeCtx, w.leaseOf(e))
	if err != nil {
		logFinalizeError(finalizeCtx, log, "failed to mark outbox event processed", err)
		return
	}

	log.InfoContext(finalizeCtx, "processed outbox event",
		"latency", latency.Round(time.Millisecond))
}

// fail records a failed attempt. The event is retried after a backoff, or dead
// lettered if the failure is permanent or attempts are used up.
func (w *Worker) fail(ctx context.Context, log *slog.Logger, e *Event, execErr error, permanent bool) {
	finalizeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
	defer cancel()

	retryDelay := w.cfg.backoff(int(e.Attempts))

	deadLettered, err := w.repo.MarkFailed(finalizeCtx, w.leaseOf(e), Failure{
		Err:        execErr,
		Permanent:  permanent,
		RetryDelay: retryDelay,
	})
	if err != nil {
		logFinalizeError(finalizeCtx, log, "failed to record outbox failure", err,
			"handler_error", execErr)
		return
	}

	if deadLettered {
		log.ErrorContext(finalizeCtx, "outbox event dead lettered",
			"max_attempts", e.MaxAttempts, "permanent", permanent, "error", execErr)
		return
	}

	log.WarnContext(finalizeCtx, "outbox event failed; retry scheduled",
		"retry_in", retryDelay.Round(time.Millisecond), "error", execErr)
}

// runSweeper dead letters exhausted events every SweepInterval.
func (w *Worker) runSweeper(ctx context.Context) {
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

// deadLetterExhausted sweeps until a batch comes back short.
func (w *Worker) deadLetterExhausted(ctx context.Context) {
	for ctx.Err() == nil {
		if w.sweepOnce(ctx) < exhaustedSweepLimit {
			return
		}
	}
}

// sweepOnce dead letters one batch and returns its size, or 0 on error.
func (w *Worker) sweepOnce(ctx context.Context) int {
	sweepCtx, cancel := context.WithTimeout(ctx, sweepTimeout)
	defer cancel()

	events, err := w.repo.DeadLetterExhausted(sweepCtx, exhaustedSweepLimit)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "failed to dead letter exhausted outbox events", "error", err)
		}
		return 0
	}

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

// supervised runs loop under supervise and releases the worker's WaitGroup
// slot when the loop exits for good.
func (w *Worker) supervised(ctx context.Context, name string, loop func(context.Context)) {
	defer w.wg.Done()
	supervise.Run(ctx, name, loop, "worker_id", w.id)
}

// leaseOf returns the fencing token for e: its ID, this worker, and the attempt
// number assigned by the claim.
func (w *Worker) leaseOf(e *Event) Lease {
	return Lease{EventID: e.ID, WorkerID: w.id, Attempt: e.Attempts}
}

// eventLogger returns a logger carrying the fields every log line about e needs.
func (w *Worker) eventLogger(e *Event) *slog.Logger {
	return slog.With(
		"event_id", e.ID,
		"event_type", e.Type,
		traceAttr(e.TraceID),
		"attempt", e.Attempts,
		"worker_id", w.id,
	)
}

// logFinalizeError logs a failed result write. ErrLeaseLost is a warning: the
// event was reclaimed and another attempt now owns it.
func logFinalizeError(ctx context.Context, log *slog.Logger, msg string, err error, extra ...any) {
	level := slog.LevelError
	if errors.Is(err, ErrLeaseLost) {
		level = slog.LevelWarn
	}

	log.Log(ctx, level, msg, append([]any{"error", err}, extra...)...)
}

// backoff returns the retry delay after the given attempt.
func backoff(attempts int) time.Duration {
	return util.Backoff(attempts, baseBackoff, maxBackoff)
}

// isPermanent reports whether err should dead letter the event immediately.
func isPermanent(err error) bool {
	return errors.Is(err, ErrFatal) || errors.Is(err, ErrInvalidHandlerPayload)
}

// traceAttr returns a "trace_id" attribute, or an empty Attr (which slog omits)
// when traceID is nil or blank.
func traceAttr(traceID *string) slog.Attr {
	val := util.FromPtr(traceID)
	if val == "" {
		return slog.Attr{}
	}
	return slog.String("trace_id", val)
}
