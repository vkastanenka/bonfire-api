// Package outbox implements a transactional outbox and lease-based background
// worker for reliable asynchronous event execution.
//
// Outbox events are constructed with [New] alongside domain state changes and
// persisted in the same database transaction so side effects are not lost if a
// process crashes or a downstream call fails. A [Worker] polls for due events,
// claims leases in PostgreSQL, renews them via a heartbeat while handlers run,
// and retries or dead-letters failures.
//
// # Quick start
//
// Construct an [Event] inside a transaction, persist it through a
// [Repository], and run a [Worker] with bound typed handlers:
//
//	type welcomePayload struct {
//		UserID uuid.UUID `json:"userId"`
//	}
//
//	meta := outbox.NewMetadata(traceID, &userID)
//	ev, err := outbox.New("user.welcome_email", meta, welcomePayload{UserID: userID}, now)
//	if err != nil {
//		return err
//	}
//	if err := txRepo.Create(ctx, ev); err != nil {
//		return err
//	}
//
//	worker := outbox.NewWorker(repo, outbox.Config{})
//	worker.RegisterHandler("user.welcome_email", outbox.BindHandler(sendWelcomeEmail))
//	worker.Start(ctx)
//	defer worker.Stop(shutdownCtx)
//
// # Envelopes and handlers
//
// Every [Event] stores a JSON-encoded [Envelope] containing [Metadata] and a
// typed payload. [Metadata] carries correlation fields such as TraceID and an
// optional UserID.
//
// Implement [TypedHandler] for strongly typed payloads and wrap it with
// [BindHandler] to produce a [Handler]:
//
//   - [BindHandler] unmarshals the raw JSON envelope into Envelope[T].
//   - If decoding fails, it wraps [ErrInvalidPayload] so the worker treats the
//     failure as permanent.
//   - If Metadata.TraceID is non-empty, it attaches the trace ID to the context
//     before calling the typed handler.
//
// # Lifecycle and leases
//
// An [Event] moves through pending, leased, processed, and dead-letter states
// backed by PostgreSQL lease columns (locked_by, lease_expires_at,
// next_attempt_at, attempts, processed_at, dead_lettered_at):
//
//   - Claiming: [Repository.ClaimPending] claims up to the available worker
//     slots (bounded by [Config.BatchSize]), sets locked_by and lease_expires_at,
//     sets next_attempt_at to the lease deadline, and increments attempts.
//   - Heartbeat: [Worker] runs a background heartbeat that calls
//     [Repository.RenewLease] periodically and cancels the handler's context
//     with [ErrLeaseLost] if the lease is lost or renewals keep failing past
//     the known deadline.
//   - Completion: On success, the event is marked processed and its lease is
//     cleared. On failure, it is dead-lettered if permanent or attempts are
//     exhausted; otherwise next_attempt_at is scheduled with equal-jittered
//     exponential backoff.
//   - Exhausted leases: Before claiming, [Repository.DeadLetterExhausted]
//     dead-letters unclaimed events whose attempts are already exhausted and
//     whose lease deadline has passed.
//
// # Retries and fatal errors
//
// Handler errors are retried with equal-jittered exponential backoff in
// [capped/2, capped), starting from 1s and capped at 15m, up to MaxAttempts.
//
// Wrap or return [ErrFatal] from a handler—or let [BindHandler] return
// [ErrInvalidPayload]—to mark an error as non-retryable. Panics inside
// [Worker.executeEvent] and unregistered event types are also recorded as
// permanent failures so a bad payload or missing handler does not spin retries
// indefinitely.
//
// # Shutdown and draining
//
// [Worker.Start] drains any initial backlog immediately before ticking every
// [Config.PollInterval], and each poll loops while the claim is full so large
// backlogs clear without waiting between ticks.
//
// [Worker.Stop] cancels the polling loop and waits for in-flight handlers until
// ctx expires. If shutdown starts after claiming events but before dispatching
// them, [Worker.releaseUnstarted] releases the leases and refunds the attempt
// count so handlers that never ran do not burn an attempt.
//
// # Design decisions
//
// Count attempts on claim. Incrementing attempts when claiming prevents a
// crashing worker from leaving an event with zero attempts and retrying it
// forever, while [Repository.ReleaseLease] refunds the attempt when an event is
// released before execution starts.
//
// Shorten handler timeout relative to lease. The handler timeout is set to 4/5
// of LeaseDuration so a hung handler times out and retries while this worker
// still owns the lease, rather than racing with another worker after expiry.
//
// Equal jitter over full jitter. Backoff picks from [capped/2, capped) rather
// than [0, capped) to avoid near-zero retry loops while still spreading retries
// across workers.
//
// Panic on duplicate registration. [Worker.RegisterHandler] panics on duplicate
// event types because handler wiring is a static startup bug, not runtime user
// input.
//
// # Pitfalls
//
// Register all handlers before Start. [Worker.handlers] is read concurrently
// after [Worker.Start] begins; mutating it afterward races with polling.
//
// Pass a shutdown context longer than handler timeouts. [Worker.Stop] waits on
// in-flight handlers and stops waiting when its context expires, so pass a
// deadline that gives running tasks room to finish or time out cleanly.
//
// Lease loss during execution. When a task context is canceled with
// [ErrLeaseLost], [Worker.executeEvent] logs a warning and returns without
// overwriting another worker's state in the database.
package outbox
