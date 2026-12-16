// Package outbox implements a transactional outbox and lease-based background
// worker for reliable asynchronous event execution.
//
// Outbox events are constructed with [New] alongside domain state changes and
// persisted in the same database transaction so side effects are not lost if a
// process crashes or a downstream call fails. A [Worker] polls for due events,
// claims leases in PostgreSQL, renews them via a heartbeat while handlers run,
// and retries or dead-letters failures. A [Janitor] deletes expired rows and
// warns when events are overdue.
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
//
//	janitor := outbox.NewJanitor(repo, outbox.JanitorConfig{})
//	janitor.Start(ctx)
//
//	// On shutdown, use a fresh context with a deadline (not the canceled signal
//	// context), longer than Config.HandlerTimeout plus a few seconds to record
//	// results:
//	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
//	defer cancel()
//	worker.Stop(shutdownCtx)
//	janitor.Stop(shutdownCtx)
//
// # Delivery guarantees
//
// Delivery is at-least-once. Lease loss, lease expiry, crashes, handler
// timeouts, and forced shutdowns all cause redelivery, so handlers must be
// idempotent. Use a natural key from the payload for deduplication of external
// side effects. [Metadata.EventID] is stable across retries and requeues, so
// pass it as the idempotency key to providers that accept one. Events written
// before it was added decode it as the zero UUID; do not use that as a key.
//
// There is no ordering guarantee across events, and none per aggregate. Events
// are claimed roughly oldest-first, but concurrent workers, retries, and backoff
// reorder execution. Needing per-key ordering would require a partition key.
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
//   - Claiming: [Repository.ClaimPending] claims up to the free worker slots
//     (Config.MaxWorkers minus running handlers) of the event types the worker
//     has handlers for, sets locked_by and lease_expires_at, sets
//     next_attempt_at to the lease deadline, and increments attempts. The claim
//     runs on a context detached from shutdown, so a cancellation cannot strand
//     a claim the database already committed.
//   - Heartbeat: while a handler runs, [Worker] calls [Repository.RenewLease]
//     periodically and cancels the handler's context with [ErrLeaseLost] if the
//     lease is lost, or if renewals keep failing past the last known deadline.
//     Renewal stops once the handler's context ends (timeout or lease loss), so
//     a handler that ignores cancellation cannot hold an event forever.
//   - Fencing: every write that finalizes or renews a lease matches both
//     locked_by and the attempt number recorded at claim (a [Lease]). Since each
//     claim increments attempts, a stale run cannot overwrite a newer claim,
//     even one made by the same worker.
//     (Requeueing resets attempts, so this does not cover a run that is still
//     stuck after its event was dead-lettered and requeued.)
//   - Completion: on success the event is marked processed and its lease is
//     cleared. On failure the database dead-letters it if the error is permanent
//     or attempts are exhausted; otherwise next_attempt_at is scheduled with
//     equal-jittered exponential backoff.
//   - Exhausted leases: once per poll interval, [Repository.DeadLetterExhausted]
//     dead-letters events that were claimed on their final attempt but never
//     finalized (the worker crashed, the lease expired, or recording the result
//     failed) once their lease deadline has passed. Such an event may have
//     succeeded.
//
// Lease timing and every state-transition timestamp (claim, renewal, completion,
// failure, retry scheduling, the dead-letter sweep, and cleanup) are evaluated
// with the database clock, so instances with skewed clocks cannot reclaim each
// other's live leases. Only the timestamps set when an event is created use
// application time. Within a worker, the heartbeat tracks the lease deadline on
// its own monotonic clock, measured conservatively before each database call.
//
// # Retries and fatal errors
//
// Handler errors are retried with equal-jittered exponential backoff in
// [capped/2, capped), where the first retry waits between 1s and 2s, and the
// cap is 15m, up to the event's MaxAttempts (12 by default, which spans roughly
// 25 to 50 minutes of retries; the database has no default).
//
// Wrap or return [ErrFatal] from a handler, or let [BindHandler] return
// [ErrInvalidPayload], to mark an error as non-retryable. Panics in a handler
// and an unregistered event type are also recorded as permanent failures, so a
// bad payload does not spin retries indefinitely.
//
// # Rolling deploys and mixed versions
//
// A [Worker] claims only the event types it has registered handlers for, so
// instances running different application versions can share one table safely:
// an old instance ignores types it does not know instead of dead-lettering them,
// and any instance that does know them claims them. The worker freezes its type
// list at [Worker.Start].
//
// Unknown types wait silently. The [Janitor] logs a warning when the oldest due
// event exceeds [JanitorConfig.StaleThreshold], which surfaces a missing handler
// or a stuck worker; [Repository.OldestDueAge] exposes the same value for
// metrics.
//
// Adding or removing handlers:
//
//   - Adding: register the handler before [Worker.Start] and deploy. Ship it
//     no later than the code that produces the type.
//   - Removing: stop producing the type, wait until no pending events of that
//     type remain, then delete the handler. Otherwise the events are never
//     claimed.
//
// Payload compatibility. During a rollout, old code may read events written by
// new code and the reverse, so payloads must evolve compatibly:
//
//   - Only add optional fields. Never rename or remove a field or change its
//     type. A changed field type fails to decode, which [BindHandler] reports as
//     [ErrInvalidPayload], dead-lettering the event on its first attempt.
//   - Treat a missing field as "old behavior": it decodes as its zero value.
//   - For a breaking change, introduce a new event type (for example
//     "user.welcome_email.v2"). Release one adds the v2 handler; release two
//     switches producers to v2.
//
// # Shutdown and draining
//
// [Worker.Start] drains any initial backlog immediately and then ticks every
// [Config.PollInterval]. Each poll loops while the claim is full, and a worker
// slot freeing up wakes the loop when a backlog is likely, so throughput tracks
// handler speed rather than the poll interval.
//
// [Worker.Stop] cancels the polling loop and waits for in-flight handlers until
// ctx expires. If shutdown begins after claiming events but before dispatching
// them, the worker releases the leases and refunds the attempt so handlers that
// never ran do not burn an attempt. Handlers that outlive ctx keep their leases;
// another instance reclaims the events once the leases lapse, at the cost of a
// duplicate execution.
//
// # Design decisions
//
// Count attempts on claim. Incrementing attempts when claiming prevents a
// crashing worker from leaving an event with zero attempts and retrying it
// forever; releasing an event before execution starts refunds the attempt.
//
// Fence with the attempt number. locked_by identifies a worker process, not a
// single claim, so it alone cannot tell a stale run from a fresh claim by the
// same process. Matching the attempt number as well can.
//
// Independent handler timeout. [Config.HandlerTimeout] bounds each handler run
// and is deliberately decoupled from [Config.LeaseDuration]. The lease stays
// short so events held by a crashed worker are reclaimed quickly, while the
// heartbeat keeps it alive for as long as the handler is healthy. A hung handler
// is canceled by the timeout while this worker still owns the event; renewal
// then stops so the lease can lapse.
//
// Claim by type. Filtering claims by registered handler types makes mixed-version
// fleets safe without relying on deploy ordering.
//
// Equal jitter over full jitter. Backoff picks from [capped/2, capped) rather
// than [0, capped) to avoid near-zero retry loops while still spreading retries
// across workers.
//
// One decider for failure. The database decides between retry and dead-letter
// (permanent or exhausted), and reports the outcome back, so the rule lives in
// one place.
//
// Panic on misuse. [Worker.RegisterHandler] panics on duplicate registration or
// registration after Start, and [Worker.Start] panics if called twice, because
// handler wiring is a static startup bug, not runtime input.
//
// Polling with wake-ups. Claiming is poll-based and does not depend on a cursor,
// so transactions that commit late are still picked up. Visibility depends on
// next_attempt_at, not on insertion order.
//
// # Pitfalls
//
// Register all handlers before [Worker.Start]. The handler map and type list are
// read concurrently afterwards.
//
// Pass a fresh shutdown context to [Worker.Stop] with a deadline longer than
// [Config.HandlerTimeout] plus a few seconds. A context already canceled by a
// signal returns immediately and abandons in-flight work.
//
// Handlers must honor their context. A handler that ignores cancellation holds
// its worker slot until it returns. Once the timeout fires its lease is no
// longer renewed, so the event can be retried (and run concurrently with the
// stuck call) after the lease lapses.
//
// Lease loss during execution. When a handler's context is canceled with
// [ErrLeaseLost], the worker logs a warning. If the handler still succeeded it
// tries to record the result (a no-op if another worker owns the event);
// otherwise it returns without overwriting another worker's state.
package outbox

// Under a backlog, each finished handler wakes the loop, which claims the one free slot. That is at most one extra cheap indexed query per event, and each event already costs a claim share plus a MarkProcessed write, plus the handler's own network I/O (email or webhook, tens to hundreds of ms). The claim round trip is noise next to that. The wake channel has capacity 1, so bursts of completions coalesce into a single poll rather than a stampede.

// If you ever want to batch claims, the simple change is to signal only when enough slots are free:

// go
// func (w *Worker) signalSlotFreed() {
// 	if !w.backlog.Load() {
// 		return
// 	}
// 	if cap(w.sem)-len(w.sem) < max(1, cap(w.sem)/4) {
// 		return
// 	}
// 	select {
// 	case w.wake <- struct{}{}:
// 	default:
// 	}
// }

// The cost is that up to a quarter of your workers can sit idle until the threshold is reached, so this trades throughput for fewer queries. I wouldn't make that trade until measurements show claim load is a problem.
