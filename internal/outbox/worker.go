package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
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
	defaultPollInterval  = 2 * time.Second
	defaultLeaseDuration = 30 * time.Second
	defaultBatchSize     = 50
	defaultMaxWorkers    = 10
	defaultMaxAttempts   = 3
	maxLastErrorLen      = 4096

	renewTimeout    = 2 * time.Second
	finalizeTimeout = 3 * time.Second
)

// Config controls Worker polling, leasing, and concurrency behavior.
// Zero values fall back to package defaults.
type Config struct {
	PollInterval  time.Duration
	LeaseDuration time.Duration
	BatchSize     int // max events claimed per poll
	MaxWorkers    int // max handlers running concurrently
}

// withDefaults returns a copy of c with non-positive fields replaced by defaults.
func (c Config) withDefaults() Config {
	if c.PollInterval <= 0 {
		c.PollInterval = defaultPollInterval
	}
	if c.LeaseDuration <= 0 {
		c.LeaseDuration = defaultLeaseDuration
	}
	if c.BatchSize <= 0 {
		c.BatchSize = defaultBatchSize
	}
	if c.MaxWorkers <= 0 {
		c.MaxWorkers = defaultMaxWorkers
	}
	return c
}

// Worker polls for pending outbox events, leases them, and executes registered
// handlers concurrently while renewing active leases.
type Worker struct {
	id     uuid.UUID
	repo   *Repository
	cfg    Config
	sem    chan struct{}
	wg     sync.WaitGroup
	cancel context.CancelFunc

	// handlers must be fully registered before Start; it is read concurrently afterwards.
	handlers map[string]Handler
}

// NewWorker constructs a Worker backed by repo with cfg applied.
func NewWorker(repo *Repository, cfg Config) *Worker {
	cfg = cfg.withDefaults()

	return &Worker{
		id:       uuid.New(),
		repo:     repo,
		cfg:      cfg,
		sem:      make(chan struct{}, cfg.MaxWorkers),
		handlers: make(map[string]Handler),
	}
}

// RegisterHandler associates handler with eventType, panicking if eventType is
// already registered.
func (w *Worker) RegisterHandler(eventType string, handler Handler) {
	if _, exists := w.handlers[eventType]; exists {
		panic(fmt.Sprintf("outbox worker: handler for event %q is already registered", eventType))
	}

	w.handlers[eventType] = handler
}

// Start launches the background polling loop until ctx is canceled or Stop is called.
func (w *Worker) Start(ctx context.Context) {
	loopCtx, cancel := context.WithCancel(ctx)
	w.cancel = cancel

	w.wg.Add(1)
	go func() {
		defer w.wg.Done()

		slog.InfoContext(loopCtx, "initializing outbox worker", "worker_id", w.id)

		w.drain(loopCtx)

		ticker := time.NewTicker(w.cfg.PollInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				w.drain(loopCtx)
			case <-loopCtx.Done():
				slog.InfoContext(loopCtx, "stopping outbox worker", "worker_id", w.id)
				return
			}
		}
	}()
}

// Stop cancels the polling loop and waits for in-flight handlers to finish
// until ctx expires.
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

// drain polls repeatedly while each poll fills its claim limit so backlogs clear
// without waiting for the next tick.
func (w *Worker) drain(ctx context.Context) {
	for ctx.Err() == nil && w.poll(ctx) {
	}
}

// poll claims up to the available concurrency slots (bounded by BatchSize) and
// dispatches each event to its own goroutine. It reports whether the claim was
// full, indicating more due events may be waiting.
func (w *Worker) poll(ctx context.Context) bool {
	limit := min(w.cfg.BatchSize, cap(w.sem)-len(w.sem))
	if limit <= 0 {
		return false
	}

	now := time.Now()

	if n, err := w.repo.DeadLetterExhausted(ctx, now); err != nil {
		if !errors.Is(err, context.Canceled) {
			slog.ErrorContext(ctx, "failed to dead-letter exhausted outbox events", "error", err)
		}
	} else if n > 0 {
		slog.WarnContext(ctx, "dead-lettered outbox events that exhausted their attempts", "count", n)
	}

	events, err := w.repo.ClaimPending(ctx, w.id, now.Add(w.cfg.LeaseDuration), now, limit)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			slog.ErrorContext(ctx, "failed to claim outbox events", "error", err)
		}
		return false
	}

	if len(events) == 0 {
		return false
	}

	// Shutdown began between claiming and dispatching: hand the events back.
	if ctx.Err() != nil {
		w.releaseUnstarted(ctx, events)
		return false
	}

	for _, e := range events {
		// Only this goroutine acquires slots and we claimed at most the free
		// count, so this never blocks.
		w.sem <- struct{}{}
		w.wg.Add(1)

		go func(e *Event) {
			defer w.wg.Done()
			defer func() { <-w.sem }()
			w.executeEvent(ctx, e)
		}(e)
	}

	return len(events) == limit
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
func (w *Worker) executeEvent(ctx context.Context, event *Event) {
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
	// bounded by the handler timeout and canceled early if the lease is lost.
	timeoutCtx, cancelTimeout := context.WithTimeout(context.WithoutCancel(ctx), w.handlerTimeout())
	defer cancelTimeout()

	taskCtx, cancelTask := context.WithCancelCause(timeoutCtx)
	defer cancelTask(nil)

	stopHeartbeat := w.startHeartbeat(ctx, event, cancelTask)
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
// when permanent or attempts are exhausted.
func (w *Worker) handleFailure(ctx context.Context, event *Event, execErr error, permanent bool) {
	finalizeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
	defer cancel()

	event.markFailure(execErr, permanent, time.Now())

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
	} else {
		slog.WarnContext(finalizeCtx, "outbox event failed; retry scheduled",
			append(attrs, "next_attempt_at", event.NextAttemptAt)...)
	}

	if err := w.repo.Fail(finalizeCtx, event, w.id); err != nil {
		w.logFinalizeError(finalizeCtx, "failed to record outbox failure state", event, err)
	}
}

// startHeartbeat periodically renews event's lease until stop is called.
// It cancels taskCtx via cancelTask if the lease is lost or renewals fail past
// the known lease deadline. stop is idempotent and waits for the goroutine to exit.
func (w *Worker) startHeartbeat(
	ctx context.Context,
	event *Event,
	cancelTask context.CancelCauseFunc,
) (stop func()) {
	leaseDeadline := time.Now().Add(w.cfg.LeaseDuration)
	if event.LeaseExpiresAt != nil {
		leaseDeadline = *event.LeaseExpiresAt
	}

	eventID := event.ID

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

			now := time.Now()
			newLease := now.Add(w.cfg.LeaseDuration)

			renewCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renewTimeout)
			err := w.repo.RenewLease(renewCtx, eventID, w.id, newLease, now)
			cancel()

			switch {
			case err == nil:
				leaseDeadline = newLease

			case errors.Is(err, ErrLeaseLost) || now.After(leaseDeadline):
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
// to a warning because lease loss can occur during races or timeouts.
func (w *Worker) logFinalizeError(ctx context.Context, msg string, event *Event, err error) {
	level := slog.LevelError
	if errors.Is(err, ErrLeaseLost) {
		level = slog.LevelWarn
	}

	slog.Log(ctx, level, msg,
		"event_id", event.ID,
		"worker_id", w.id,
		"error", err,
	)
}

// handlerTimeout returns the execution timeout for a single handler, set shorter
// than LeaseDuration so a hung handler fails while the worker still holds the lease.
func (w *Worker) handlerTimeout() time.Duration {
	return w.cfg.LeaseDuration * 4 / 5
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
