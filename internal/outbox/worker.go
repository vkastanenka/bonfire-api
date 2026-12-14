package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

var (
	// ErrFatal marks an event execution error as non-retryable, causing the worker
	// to dead-letter the event immediately.
	ErrFatal = errors.New("outbox: fatal execution error")
)

// Default worker tuning and timeout constants.
const (
	defaultPollInterval   = 2 * time.Second
	defaultLeaseDuration  = 30 * time.Second
	defaultHandlerTimeout = 30 * time.Second
	defaultBatchSize      = 50
	defaultMaxWorkers     = 10

	renewTimeout    = 2 * time.Second
	finalizeTimeout = 3 * time.Second
)

// Config controls Worker polling, leasing, and concurrency behavior.
// Zero values fall back to package defaults.
type Config struct {
	// PollInterval is the fallback tick for picking up newly due events and
	// running the dead-letter sweep.
	PollInterval time.Duration

	// LeaseDuration is how long a claim lasts without renewal. Keep it short so
	// events held by a crashed worker are reclaimed quickly; the heartbeat keeps
	// it alive while a handler is healthy.
	LeaseDuration time.Duration

	// HandlerTimeout bounds a single handler execution. It is independent of
	// LeaseDuration because the heartbeat renews the lease for the whole run.
	HandlerTimeout time.Duration

	// BatchSize is the maximum number of events claimed per poll. Each poll also
	// claims no more than the free worker slots, so values above MaxWorkers are
	// clamped to MaxWorkers.
	BatchSize int

	// MaxWorkers is the maximum number of handlers running concurrently.
	MaxWorkers int
}

// withDefaults returns a copy of c with non-positive fields replaced by defaults.
func (c Config) withDefaults() Config {
	if c.PollInterval <= 0 {
		c.PollInterval = defaultPollInterval
	}
	if c.LeaseDuration <= 0 {
		c.LeaseDuration = defaultLeaseDuration
	}
	if c.HandlerTimeout <= 0 {
		c.HandlerTimeout = defaultHandlerTimeout
	}
	if c.MaxWorkers <= 0 {
		c.MaxWorkers = defaultMaxWorkers
	}
	if c.BatchSize <= 0 {
		c.BatchSize = defaultBatchSize
	}
	c.BatchSize = min(c.BatchSize, c.MaxWorkers)
	return c
}

// Worker polls for pending outbox events, leases them, and executes registered
// handlers concurrently while renewing active leases.
//
// A Worker only claims event types it has a handler for, so instances running
// different versions of the application can safely share one table.
type Worker struct {
	id      uuid.UUID
	repo    *Repository
	cfg     Config
	sem     chan struct{}
	wg      sync.WaitGroup
	cancel  context.CancelFunc
	started atomic.Bool

	// wake nudges the poll loop when a slot frees up. Buffered(1) so signals
	// coalesce and senders never block.
	wake chan struct{}
	// backlog is true when the last claim filled its limit, i.e. more due
	// events are probably waiting. It gates wake signals so an idle worker
	// doesn't query on every completion.
	backlog atomic.Bool

	// handlers and types must be fully populated before Start; both are
	// read-only (and read concurrently) afterwards.
	handlers map[string]Handler
	types    []string
}

// NewWorker constructs a Worker backed by repo with cfg applied.
func NewWorker(repo *Repository, cfg Config) *Worker {
	cfg = cfg.withDefaults()

	return &Worker{
		id:       uuid.New(),
		repo:     repo,
		cfg:      cfg,
		sem:      make(chan struct{}, cfg.MaxWorkers),
		wake:     make(chan struct{}, 1),
		handlers: make(map[string]Handler),
	}
}

// RegisterHandler associates handler with eventType. It panics if eventType is
// already registered or if the worker has started, because handler wiring is a
// static startup concern. It is not safe for concurrent use.
func (w *Worker) RegisterHandler(eventType string, handler Handler) {
	if w.started.Load() {
		panic("outbox worker: RegisterHandler called after Start")
	}

	if _, exists := w.handlers[eventType]; exists {
		panic(fmt.Sprintf("outbox worker: handler for event %q is already registered", eventType))
	}

	w.handlers[eventType] = handler
}

// Start launches the background polling loop until ctx is canceled or Stop is
// called. It panics if called more than once.
func (w *Worker) Start(ctx context.Context) {
	if !w.started.CompareAndSwap(false, true) {
		panic("outbox worker: Start called more than once")
	}

	w.types = make([]string, 0, len(w.handlers))
	for t := range w.handlers {
		w.types = append(w.types, t)
	}
	if len(w.types) == 0 {
		slog.WarnContext(ctx, "outbox worker has no handlers registered; it will claim nothing",
			"worker_id", w.id,
		)
	}

	loopCtx, cancel := context.WithCancel(ctx)
	w.cancel = cancel

	w.wg.Add(1)
	go w.run(loopCtx)
}

// run is the polling loop. The dead-letter sweep runs once per tick rather than
// on every poll so a large backlog doesn't multiply its cost.
func (w *Worker) run(ctx context.Context) {
	defer w.wg.Done()

	slog.InfoContext(ctx, "initializing outbox worker",
		"worker_id", w.id,
		"event_types", w.types,
	)

	w.deadLetterExhausted(ctx)
	w.drain(ctx)

	ticker := time.NewTicker(w.cfg.PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			w.deadLetterExhausted(ctx)
		case <-w.wake:
		case <-ctx.Done():
			slog.InfoContext(ctx, "stopping outbox worker", "worker_id", w.id)
			return
		}

		w.drain(ctx)
	}
}

// Stop cancels the polling loop and waits for in-flight handlers to finish
// until ctx expires. Handlers run for at most Config.HandlerTimeout, so ctx
// should allow at least that long for a fully clean drain. Pass a fresh
// context with a deadline, not one already canceled by a shutdown signal. If
// ctx expires first, remaining events keep their leases and are reclaimed by
// another worker once the leases lapse.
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

// deadLetterExhausted dead-letters events that used their final attempt and
// never finalized.
func (w *Worker) deadLetterExhausted(ctx context.Context) {
	n, err := w.repo.DeadLetterExhausted(ctx)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			slog.ErrorContext(ctx, "failed to dead-letter exhausted outbox events", "error", err)
		}
		return
	}

	if n > 0 {
		slog.WarnContext(ctx, "dead-lettered outbox events that exhausted their attempts", "count", n)
	}
}

// drain polls repeatedly while each poll fills its claim limit so backlogs clear
// without waiting for the next tick.
func (w *Worker) drain(ctx context.Context) {
	for ctx.Err() == nil && w.poll(ctx) {
	}
}

// poll claims up to the available concurrency slots (bounded by BatchSize) of
// the registered event types and dispatches each event to its own goroutine. It
// reports whether the claim was full, indicating more due events may be waiting.
func (w *Worker) poll(ctx context.Context) bool {
	if len(w.types) == 0 {
		return false
	}

	limit := min(w.cfg.BatchSize, cap(w.sem)-len(w.sem))
	if limit <= 0 {
		// All slots busy: leave backlog untouched so completions keep waking us.
		return false
	}

	// Captured before the claim so the local lease deadline is conservative:
	// the database assigns the lease strictly after this instant.
	claimStart := time.Now()

	events, err := w.repo.ClaimPending(ctx, w.id, w.cfg.LeaseDuration, w.types, limit)
	if err != nil {
		w.backlog.Store(false)
		if !errors.Is(err, context.Canceled) {
			slog.ErrorContext(ctx, "failed to claim outbox events", "error", err)
		}
		return false
	}

	if len(events) == 0 {
		w.backlog.Store(false)
		return false
	}

	// Shutdown began between claiming and dispatching: hand the events back.
	if ctx.Err() != nil {
		w.releaseUnstarted(ctx, events)
		return false
	}

	full := len(events) == limit
	w.backlog.Store(full) // before dispatching, so no completion can miss it

	for _, e := range events {
		// Only this goroutine acquires slots and we claimed at most the free
		// count, so this never blocks.
		w.sem <- struct{}{}
		w.wg.Add(1)

		go func(e *Event) {
			defer w.wg.Done()
			defer func() {
				<-w.sem
				w.signalSlotFreed()
			}()
			w.executeEvent(ctx, e, claimStart)
		}(e)
	}

	return full
}

// signalSlotFreed wakes the poll loop if a backlog is likely waiting. It never blocks.
func (w *Worker) signalSlotFreed() {
	if !w.backlog.Load() {
		return
	}

	select {
	case w.wake <- struct{}{}:
	default: // a wake is already pending
	}
}

// releaseUnstarted releases leases for claimed events whose handlers never ran,
// refunding the attempt counter.
func (w *Worker) releaseUnstarted(ctx context.Context, events []*Event) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
	defer cancel()

	for _, e := range events {
		e.releaseLease(time.Now())

		if err := w.repo.ReleaseLease(releaseCtx, e, w.id); err != nil {
			w.logFinalizeError(releaseCtx, "failed to release unstarted outbox event", e, err)
		}
	}
}

// executeEvent runs the registered handler for event with a bounded timeout
// and heartbeat lease renewal, recording success or failure afterward.
// claimStart is the instant just before the event was claimed.
func (w *Worker) executeEvent(ctx context.Context, event *Event, claimStart time.Time) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "recovered from panic during outbox event execution",
				"event_id", event.ID,
				"event_type", event.Type,
				"panic", r,
			)
			w.handleFailure(ctx, event, fmt.Errorf("panic during execution: %v", r), true)
		}
	}()

	// Unreachable while claims are filtered by type; kept as a safety net.
	handler, ok := w.handlers[event.Type]
	if !ok {
		slog.WarnContext(ctx, "no handler registered for outbox event type",
			"event_id", event.ID,
			"event_type", event.Type,
		)
		w.handleFailure(ctx, event, fmt.Errorf("no handler registered for event type: %s", event.Type), true)
		return
	}

	// Handlers run detached from shutdown so in-flight work drains. They are
	// bounded by HandlerTimeout and canceled early if the lease is lost. The
	// heartbeat keeps the lease alive for the whole run, so the timeout does
	// not need to fit inside a single lease period.
	timeoutCtx, cancelTimeout := context.WithTimeout(context.WithoutCancel(ctx), w.cfg.HandlerTimeout)
	defer cancelTimeout()

	taskCtx, cancelTask := context.WithCancelCause(timeoutCtx)
	defer cancelTask(nil)

	stopHeartbeat := w.startHeartbeat(ctx, event.ID, claimStart.Add(w.cfg.LeaseDuration), cancelTask)
	defer stopHeartbeat() // covers a panicking handler
	execErr := handler(taskCtx, event.Payload)
	stopHeartbeat() // no renew may race with finalization below

	if errors.Is(context.Cause(taskCtx), ErrLeaseLost) {
		slog.WarnContext(ctx, "outbox lease lost during execution; another worker may own the event",
			"event_id", event.ID,
			"event_type", event.Type,
		)
		return
	}

	if execErr != nil {
		w.handleFailure(ctx, event, execErr, isPermanent(execErr))
		return
	}

	w.handleSuccess(ctx, event)
}

// handleSuccess marks event as processed and persists the state transition.
func (w *Worker) handleSuccess(ctx context.Context, event *Event) {
	event.markProcessed(time.Now())

	finalizeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
	defer cancel()

	if err := w.repo.MarkProcessed(finalizeCtx, event, w.id); err != nil {
		w.logFinalizeError(finalizeCtx, "failed to mark outbox event as processed", event, err)
		return
	}

	slog.DebugContext(finalizeCtx, "processed outbox event",
		"event_id", event.ID,
		"event_type", event.Type,
	)
}

// handleFailure records event failure, scheduling a retry or dead-lettering
// when permanent or attempts are exhausted. The outcome is logged only after it
// has been persisted.
func (w *Worker) handleFailure(ctx context.Context, event *Event, execErr error, permanent bool) {
	finalizeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
	defer cancel()

	event.markFailure(execErr, permanent, time.Now())

	if err := w.repo.Fail(finalizeCtx, event, w.id); err != nil {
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

	if event.IsDeadLetter() {
		slog.ErrorContext(finalizeCtx, "outbox event dead-lettered", attrs...)
		return
	}

	slog.WarnContext(finalizeCtx, "outbox event failed; retry scheduled",
		append(attrs, "next_attempt_at", event.NextAttemptAt)...)
}

// startHeartbeat periodically renews the event's lease until stop is called.
// leaseDeadline is the latest instant, on the local monotonic clock, that the
// lease is known to remain valid; it is advanced after each successful renewal.
// The heartbeat cancels the task via cancelTask if the lease is lost or renewals
// fail past that deadline; a transient error just retries. stop is idempotent
// and waits for the goroutine to exit (up to one in-flight renewal).
func (w *Worker) startHeartbeat(
	ctx context.Context,
	eventID uuid.UUID,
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
			case <-ticker.C:
			}

			// Measured before the call: the database extends the lease strictly
			// after this instant, so the deadline we record is conservative.
			sentAt := time.Now()

			renewCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renewTimeout)
			err := w.repo.RenewLease(renewCtx, eventID, w.id, w.cfg.LeaseDuration)
			cancel()

			switch {
			case err == nil:
				leaseDeadline = sentAt.Add(w.cfg.LeaseDuration)

			case errors.Is(err, ErrLeaseLost) || time.Now().After(leaseDeadline):
				slog.WarnContext(ctx, "outbox lease lost; cancelling task context",
					"event_id", eventID,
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
					"event_id", eventID,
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

// logFinalizeError logs a state-transition write error, downgrading ErrLeaseLost
// to a warning because lease loss can occur during races or timeouts. Extra
// key/value pairs are appended to the log attributes.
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

// heartbeatInterval returns the lease renewal interval, leaving room for
// multiple renewal attempts before LeaseDuration expires.
func (w *Worker) heartbeatInterval() time.Duration {
	return max(w.cfg.LeaseDuration/3, time.Second)
}

// isPermanent reports whether err represents a non-retryable execution failure.
func isPermanent(err error) bool {
	return errors.Is(err, ErrFatal) || errors.Is(err, ErrInvalidPayload)
}
