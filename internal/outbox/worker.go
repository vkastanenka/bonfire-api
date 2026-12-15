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

const (
	defaultPollInterval   = 5 * time.Second
	defaultLeaseDuration  = 30 * time.Second
	defaultHandlerTimeout = 15 * time.Second
	defaultMaxWorkers     = 4
	claimTimeout          = 5 * time.Second
	renewTimeout          = 2 * time.Second
	finalizeTimeout       = 5 * time.Second
	minLeaseDuration      = 3 * time.Second
	minHeartbeatInterval  = time.Second
	cancelGrace           = time.Second
)

const (
	baseBackoff = time.Second
	maxBackoff  = 15 * time.Minute
)

type Config struct {
	PollInterval     time.Duration
	LeaseDuration    time.Duration
	HandlerTimeout   time.Duration
	MaxWorkers       int
	MinLeaseDuration time.Duration
	MinHeartbeat     time.Duration
}

func (c Config) withDefaults() Config {
	if c.MinLeaseDuration <= 0 {
		c.MinLeaseDuration = minLeaseDuration
	}
	if c.MinHeartbeat <= 0 {
		c.MinHeartbeat = minHeartbeatInterval
	}
	if c.PollInterval <= 0 {
		c.PollInterval = defaultPollInterval
	}
	if c.LeaseDuration <= 0 {
		c.LeaseDuration = defaultLeaseDuration
	}
	c.LeaseDuration = max(c.LeaseDuration, c.MinLeaseDuration)
	if c.HandlerTimeout <= 0 {
		c.HandlerTimeout = defaultHandlerTimeout
	}
	if c.MaxWorkers <= 0 {
		c.MaxWorkers = defaultMaxWorkers
	}
	return c
}

type Worker struct {
	id       uuid.UUID
	repo     *Repository
	cfg      Config
	sem      chan struct{}
	wg       sync.WaitGroup
	cancel   context.CancelFunc
	started  atomic.Bool
	wake     chan struct{}
	backlog  atomic.Bool
	handlers map[string]Handler
	types    []string
}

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

func (w *Worker) RegisterHandler(eventType string, handler Handler) {
	if w.started.Load() {
		panic("outbox worker: RegisterHandler called after Start")
	}

	if _, exists := w.handlers[eventType]; exists {
		panic(fmt.Sprintf("outbox worker: handler for event %q is already registered", eventType))
	}

	w.handlers[eventType] = handler
}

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
	return w.cfg.HandlerTimeout + finalizeTimeout + cancelGrace
}

func (w *Worker) deadLetterExhausted(ctx context.Context) {
	events, err := w.repo.DeadLetterExhausted(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "failed to dead-letter exhausted outbox events", "error", err)
		}
		return
	}

	for _, e := range events {
		slog.ErrorContext(ctx, "outbox event dead-lettered",
			"event_id", e.ID,
			"event_type", e.Type,
			"attempt", e.Attempts,
			"error", "lease expired on final attempt",
		)
	}
}

func (w *Worker) drain(ctx context.Context) {
	for ctx.Err() == nil && w.poll(ctx) {
	}
}

func (w *Worker) poll(ctx context.Context) bool {
	if len(w.types) == 0 {
		return false
	}

	limit := cap(w.sem) - len(w.sem)
	if limit <= 0 {
		return false
	}

	claimStart := time.Now()
	claimCtx, cancelClaim := context.WithTimeout(context.WithoutCancel(ctx), claimTimeout)
	events, err := w.repo.ClaimPending(claimCtx, w.id, w.cfg.LeaseDuration, w.types, limit)
	cancelClaim()
	if err != nil {
		w.backlog.Store(false)
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "failed to claim outbox events", "error", err)
		}
		return false
	}

	if len(events) == 0 {
		w.backlog.Store(false)
		return false
	}

	if ctx.Err() != nil {
		w.releaseUnstarted(ctx, events)
		return false
	}

	full := len(events) == limit
	w.backlog.Store(full)

	for _, e := range events {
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

func (w *Worker) signalSlotFreed() {
	if !w.backlog.Load() {
		return
	}

	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *Worker) leaseOf(e *Event) Lease {
	return Lease{EventID: e.ID, WorkerID: w.id, Attempt: e.Attempts}
}

func (w *Worker) releaseUnstarted(ctx context.Context, events []*Event) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
	defer cancel()

	for _, e := range events {
		if err := w.repo.ReleaseLease(releaseCtx, w.leaseOf(e)); err != nil {
			w.logFinalizeError(releaseCtx, "failed to release unstarted outbox event", e, err)
		}
	}
}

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

	handlerCtx := withEventInfo(context.WithoutCancel(ctx), EventInfo{
		ID: event.ID, Type: event.Type, Attempt: event.Attempts,
	})
	timeoutCtx, cancelTimeout := context.WithTimeout(handlerCtx, w.cfg.HandlerTimeout)
	defer cancelTimeout()

	taskCtx, cancelTask := context.WithCancelCause(timeoutCtx)
	defer cancelTask(nil)

	stopHeartbeat := w.startHeartbeat(ctx, taskCtx, w.leaseOf(event), claimStart.Add(w.cfg.LeaseDuration), cancelTask)
	defer stopHeartbeat()
	execErr := handler(taskCtx, event.Payload)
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
		slog.ErrorContext(finalizeCtx, "outbox event dead-lettered", attrs...)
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
	return max(w.cfg.LeaseDuration/3, time.Second)
}

func isPermanent(err error) bool {
	return errors.Is(err, ErrFatal) || errors.Is(err, ErrInvalidPayload)
}
