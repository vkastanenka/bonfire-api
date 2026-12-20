# `internal/outbox`

A Postgres-backed transactional outbox. Domain code records an event in the
same database transaction as its state change. A background worker then
delivers each event to a registered handler with at-least-once semantics.

- **Atomic enqueue:** an event exists if and only if the transaction that wrote it commits.
- **Safe concurrency:** many workers and many instances can run against one table without double-claiming.
- **Self-healing:** crashed workers, stalled handlers, and expired leases recover without operator action.
- **Bounded:** retries are capped, concurrency is capped, and finished rows are deleted by a janitor.

## Contents

1. [Why an outbox](#why-an-outbox)
2. [Usage](#usage)
3. [Guarantees and non-guarantees](#guarantees-and-non-guarantees)
4. [Data model and event lifecycle](#data-model-and-event-lifecycle)
5. [How it works](#how-it-works)
6. [Writing handlers](#writing-handlers)
7. [Configuration](#configuration)
8. [Operating it](#operating-it)
9. [Design decisions](#design-decisions)
10. [Known limitations](#known-limitations)
11. [Testing](#testing)

---

## Why an outbox

Saving a message and then notifying other parts of the system (an email, a webhook)
is a dual write. If the process crashes between the two, or the second step fails,
the systems disagree, and there is no transaction that spans Postgres and everything else.

The outbox turns the second write into a row in the same database. The row
commits atomically with the domain change. A separate worker reads committed
rows and performs the side effect, retrying until it succeeds or the retry
budget runs out.

## Usage

### Enqueue (inside the domain transaction)

```go
err := store.ExecTx(ctx, func(ctx context.Context) error {
    msg, err := messages.Create(ctx, params)
    if err != nil {
        return err
    }

    ev, err := outbox.New(
        "message.created",
        MessageCreated{MessageID: msg.ID},
        outbox.NewOptions{TraceID: traceID},
    )
    if err != nil {
        return err
    }

    return outboxRepo.Create(ctx, ev) // commits or rolls back with the message
})
```

Use `CreateBatch` to enqueue a few events in one statement (all-or-nothing).
Calling `Create` with the _outer_ context instead of the transaction's context
commits the event independently and silently breaks the atomicity guarantee.

### Run the worker and janitor

```go
repo := outbox.NewRepository(store)

w, err := outbox.NewWorker(repo, outbox.Config{})
if err != nil {
    return err
}
w.RegisterHandler("email.sent", outbox.BindHandler(sendEmail))

j, err := outbox.NewJanitor(repo, outbox.JanitorConfig{})
if err != nil {
    return err
}

w.Start(ctx)
j.Start(ctx)

defer func() {
    sctx, cancel := context.WithTimeout(context.Background(), w.DrainTimeout())
    defer cancel()
    j.Stop(sctx)
    w.Stop(sctx)
}()
```

Register all handlers **before** `Start`. Registering after `Start`, or
registering the same type twice, panics.

---

## Guarantees and non-guarantees

### Guarantees

| #   | Guarantee                                                                                                                                                                                               | Mechanism                                                                                             |
| --- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------- |
| G1  | **Atomic enqueue.** An event is persisted if the caller's transaction commits.                                                                                                                          | Enqueueing runs on the caller's transaction context.                                                  |
| G2  | **At-least-once delivery.** An event stays claimable until it is processed or dead-lettered. A handler may run more than once for the same event.                                                       | Events leave the claimable set only by being marked processed or dead-lettered.                       |
| G3  | **One live lease per event.** The database hands out at most one active lease for an event at a time, provided handlers honor their context.                                                            | Row locking with skip-locked claims, and each claim pushes the next-attempt time to the lease expiry. |
| G4  | **Fenced finalization.** A stale worker cannot overwrite newer state.                                                                                                                                   | Every finalizing write is conditioned on the event ID, the lease owner, and the attempt number.       |
| G5  | **Bounded retries.** An event is claimed at most its attempt budget, and that count includes attempts that ended in a crash or lease expiry. It is then dead-lettered, never silently dropped.          | The claim query, the sweeper, and failure recording all enforce the attempt budget.                   |
| G6  | **Permanent failures are not retried.** Fatal errors and invalid payloads dead-letter immediately.                                                                                                      | Permanent errors are recorded as dead-lettering rather than as a retry.                               |
| G7  | **Crash recovery.** Events held by a dead worker become claimable again once their lease expires, with no operator action. Events that crashed on their final attempt are dead-lettered by the sweeper. | Leases expire by the database clock, and a periodic sweeper handles exhausted events.                 |
| G8  | **Graceful shutdown.** In-flight handlers are given time to finish and record their result. Events that were claimed but not started are released and their attempt is refunded.                        | A drain-aware stop, a recommended drain budget, and release of unstarted claims.                      |
| G9  | **Bounded load.** A worker runs a limited number of handlers at once, and each claim is sized to the free slots.                                                                                        | A concurrency semaphore, with the claim size matching the free slots.                                 |
| G10 | **Bounded storage.** Processed and dead-lettered rows are deleted after a retention window, in small batches.                                                                                           | The janitor.                                                                                          |
| G11 | **Visible backlog.** Overdue events, including events of types no handler is registered for, trigger a warning.                                                                                         | The janitor's lag check, which is deliberately not filtered by type.                                  |

### Non-guarantees

- **Not exactly-once.** Handlers must be idempotent. Duplicates occur after a crash mid-handler, a lost lease, or a failed finalize write.
- **No ordering.** Claims are FIFO by next-attempt time and ID for fairness, but concurrency, retries, and multiple workers reorder processing. Do not build logic that depends on event order.
- **No cross-event atomicity.** Each event is claimed, executed, and finalized independently.

---

## Data model and event lifecycle

There is one table, `outbox_events`. An event's state is derived from its timestamps.

| State                     | `processed_at` | `dead_lettered_at` | `locked_by` | Other                                                   |
| ------------------------- | -------------- | ------------------ | ----------- | ------------------------------------------------------- |
| Pending, due              | NULL           | NULL               | NULL        | `attempts < max_attempts`, `next_attempt_at <= now()`   |
| Pending, waiting to retry | NULL           | NULL               | NULL        | `next_attempt_at > now()`                               |
| Leased                    | NULL           | NULL               | set         | `lease_expires_at = next_attempt_at > now()`            |
| Lease expired             | NULL           | NULL               | set         | `lease_expires_at <= now()`. Due again, and reclaimable |
| Exhausted, unfinalized    | NULL           | NULL               | any         | `attempts >= max_attempts`. Awaiting the sweeper        |
| Processed                 | set            | NULL               | NULL        |                                                         |
| Dead-lettered             | NULL           | set                | NULL        | `last_error` holds the reason                           |

```mermaid
stateDiagram-v2
    [*] --> Pending: Create in the domain transaction
    Pending --> Leased: claim, attempts + 1
    Leased --> Processed: handler ok
    Leased --> Pending: handler error, retry after backoff
    Leased --> Pending: shutdown before start, attempt refunded
    Leased --> Pending: lease expired (crash or stall), due again
    Leased --> DeadLettered: permanent error or attempts used up
    Leased --> DeadLettered: lease expired on final attempt, swept
    Processed --> [*]: janitor, after retention
    DeadLettered --> [*]: janitor, after retention
```

---

## How it works

### Components

| Component                | Responsibility                                                                                         |
| ------------------------ | ------------------------------------------------------------------------------------------------------ |
| `Event`, `New`           | Validate and build an event, serialize the payload                                                     |
| `Repository`             | All SQL access: create, claim, release, finalize, sweep, delete, lag                                   |
| `Worker`                 | Poller, bounded executor, finalization, exhausted-event sweeper                                        |
| `Janitor`                | Retention deletes and lag warnings                                                                     |
| `Handler`, `BindHandler` | Handler contract and typed-payload adapter                                                             |
| Sentinel errors          | Distinguish fatal handler failures, invalid payloads, lost leases, bad config, and validation failures |

### 1. Creating events (`New`)

`New` validates before anything touches a transaction:

- Type: must be non-blank and within a length limit.
- Trace ID: optional. A blank value is treated as absent. Otherwise it is stored as given and must be within a length limit.
- Maximum attempts: optional. Leaving it unset uses a default attempt budget. A value outside the allowed range is rejected.
- Payload: JSON-marshaled, then rejected if it is empty (`{}`, `[]`, `null`) or over a size limit.

### 2. Claiming

Claiming is one SQL statement:

1. A materialized CTE selects the rows to claim: unprocessed, not dead-lettered, with attempts remaining, due now, and of a type this worker handles. Rows are ordered by next-attempt time and ID, and locked with `FOR UPDATE SKIP LOCKED`.
2. The `UPDATE` records the lease owner, sets the lease expiry and the next-attempt time to the same future moment, and increments `attempts`.

Consequences:

- **No double-claiming.** Concurrent claimers skip rows another transaction has locked. Once committed, the pushed-out next-attempt time makes the row not-due.
- **Expired leases are reclaimed by the same query.** An expired lease has its next-attempt time in the past, so it is simply due again. Reclaiming increments `attempts`, which is what invalidates the previous holder's fencing token.
- **Type filtering.** Workers only claim types they have handlers for. This prevents a rolling deploy from running events a not-yet-updated worker does not understand. The cost is that events of a type nobody handles stay pending indefinitely, which the janitor's lag warning exposes.
- **Statement start time.** The claim is a single autocommit statement, so `now()` reflects the statement rather than an earlier `BEGIN`. Run it on the pool, not inside a transaction.

### 3. Fencing token

Every finalizing write (marking processed, marking failed, releasing an
unstarted lease) is conditioned on the event ID, the lease owner, and the
attempt number. Including the attempt number matters: the _same_ worker can
reclaim the _same_ event after its lease lapses. The worker ID alone would not
distinguish the old attempt from the new one, but the attempt number does.

Marking processed or failed returns `ErrLeaseLost` when no row matches
(reclaimed, dead-lettered, or already finalized). Releasing unstarted leases
instead reports how many it released and skips the ones already lost.

The fence does **not** check lease expiry. A handler that finishes after its
lease lapsed can still record its result, as long as nobody has reclaimed the
event in the meantime.

### 4. Executing

The poller goroutine drains due events:

- It sizes each claim to the free concurrency slots, so dispatch never blocks.
- Every time a handler finishes, it frees its slot and wakes the poller, which claims again immediately instead of waiting for the next poll. A backlog therefore drains at full speed.
- Each event runs in its own goroutine. Panics are recovered and treated as transient failures.

Each handler runs with:

- A context detached from shutdown cancellation, so in-flight work is not aborted mid side effect during `Stop`.
- A per-handler deadline.
- `EventInfo` (ID, type, attempt, trace ID) available through `EventInfoFrom(ctx)`.

### 5. Lease sizing

The worker does not renew leases. Instead, config validation enforces that the
lease is at least as long as the handler timeout plus the time allowed to
record a result, so a handler that honors its context always finishes and
records its outcome before its lease can lapse.

A handler that ignores its context and runs past the lease can be reclaimed and
run again concurrently.

### 6. Finalizing

| Handler outcome                                  | Action                                                                                |
| ------------------------------------------------ | ------------------------------------------------------------------------------------- |
| Returns `nil`                                    | Mark processed, which also records end-to-end latency                                 |
| Returns an error                                 | Mark failed: reschedule with backoff, or dead-letter if attempts are used up          |
| Returns `ErrFatal` or `ErrInvalidHandlerPayload` | Mark failed as permanent, dead-lettered immediately                                   |
| Panics                                           | Recovered, marked failed as a transient error                                         |
| The finalize write returns `ErrLeaseLost`        | Logged as a warning, no change. The event was reclaimed and the newer attempt owns it |
| The finalize write fails for another reason      | Logged as an error. The lease eventually expires and the event is retried             |

Finalization uses a context detached from shutdown, with its own timeout, so a
handler that already finished still records its result while the worker stops.

### 7. Retry and backoff

The delay after a failed attempt is capped exponential backoff: it grows with
each attempt until it reaches a ceiling. An event that always fails is
dead-lettered once its attempt budget is used up, so total retry time is
bounded by the budget and the backoff schedule.

Lease-expiry retries (crash, stall) skip backoff: the event is simply due again
when its lease lapses.

### 8. Sweeper

Claims require attempts to remain, so an event that burned its final attempt
without being finalized (a crash, or a stalled handler) can never be claimed
again. The sweeper runs periodically, finds unprocessed, undead-lettered rows
with no attempts left whose lease has expired, dead-letters them, and records
`lease expired on final attempt` (plus the previous error, truncated) in
`last_error`.

Only expired leases match, so a live final attempt is never touched. Clearing
the lease owner also fences out any late finalize from the original worker.
Concurrent sweepers split the backlog with `SKIP LOCKED`. Each sweep works in
small batches and repeats until a batch comes back short.

### 9. Graceful shutdown

`Stop` cancels the poller and sweeper, then waits for in-flight handlers and
their finalization, bounded by the caller's context. `DrainTimeout()` returns a
recommended budget that covers a handler finishing and recording its result.

- A claim that is in flight when shutdown starts is allowed to finish. If the context is canceled before dispatch, the claimed events are released with their attempts refunded, so an aborted claim does not burn retries.
- If `Stop` times out, or the process is killed, leases simply expire and the events are reclaimed. Each costs one attempt.

### 10. Janitor

On a fixed interval (the first sweep runs one interval after `Start`), the
janitor:

1. Checks lag first, so a long purge cannot delay the warning. It warns if the most overdue claimable event is past a lag threshold. The warning repeats on every sweep while the lag persists.
2. Purges processed events past their retention window and dead-lettered events past theirs (measured from when they were dead-lettered).

Purging deletes in small batches, each statement with its own timeout, and
keeps going until a batch comes back short (the backlog is cleared), an error
occurs, or the context is canceled. Each statement is short, so no single
transaction holds locks for long. The janitor logs how many rows it purged per
kind. It never deletes unprocessed events and is safe to run on every instance.

### 11. Clocks

Lease expiry, backoff scheduling, and retention all use the database
`now()`, so clock skew between application hosts is irrelevant. The worker keeps
no local lease timers.

---

## Writing handlers

A handler is `func(ctx context.Context, payload []byte) error`, or use
`BindHandler` for a typed payload.

1. **Be idempotent.** Delivery is at-least-once. Use `EventInfoFrom(ctx).ID` as an idempotency key in the downstream system. Do not rely on the outbox table for deduplication: processed rows are deleted after their retention window.
2. **Honor `ctx`.** It is canceled when the handler timeout elapses. Because leases are not renewed, a handler that ignores cancellation and outlives its lease can overlap with a reclaimed attempt.
3. **Choose the return value deliberately.**
   - `nil`: success.
   - Any other error: transient, retried with backoff.
   - An error wrapping `outbox.ErrFatal`: permanent, dead-lettered immediately. Use it for failures retrying cannot fix.
   - `BindHandler` wraps JSON decode errors in `ErrInvalidHandlerPayload`, which is permanent.
4. **Keep it short.** Handlers are capped by the handler timeout, and the lease must always be longer. For long work, hand off to something durable and return.
5. **One handler per type.** A worker only claims types it has handlers for.

---

## Configuration

A zero field takes its default. A negative or inconsistent value is rejected
with `ErrConfigInvalid`.

### Worker

| Setting         | Purpose                                                                                                   |
| --------------- | --------------------------------------------------------------------------------------------------------- |
| Poll interval   | Upper bound on pickup latency when idle                                                                   |
| Lease duration  | How long a claim holds an event. Must exceed the handler timeout plus the time allowed to record a result |
| Handler timeout | Per-handler context deadline                                                                              |
| Concurrency     | Maximum concurrent handlers per worker, within a supported range                                          |
| Sweep interval  | How often exhausted events are dead-lettered                                                              |

### Janitor

| Setting               | Purpose                                |
| --------------------- | -------------------------------------- |
| Interval              | How often it checks lag and purges     |
| Processed retention   | How long processed events are kept     |
| Dead-letter retention | How long dead-lettered events are kept |

### Per-event settings

| Setting          | Purpose                                                                                                            |
| ---------------- | ------------------------------------------------------------------------------------------------------------------ |
| Maximum attempts | The event's attempt budget, set through `NewOptions`. Unset uses the default, and out-of-range values are rejected |
| Trace ID         | Optional correlation ID, set through `NewOptions`                                                                  |

---

## Design decisions

**Lease-based claiming instead of a status column.** A `processing` status
needs a separate "stuck" detector. Here a lease is just `next_attempt_at` pushed
into the future, so crash recovery is built into the claim query. A dead
worker's events become due when the lease lapses.

**Fixed leases instead of heartbeats.** Renewing leases would allow long
handlers, but adds a goroutine per event, a renewal write path, and a second
failure mode to reason about. Instead, config validation guarantees the lease
outlasts the handler timeout plus finalization. The cost is that handlers are
capped by the handler timeout.

**Attempt number in the fencing token.** Fencing on worker ID alone cannot
tell a worker's old attempt from its own reclaim. The attempt number makes
every finalizing write unambiguous.

**Attempts are incremented at claim time.** A crash mid-handler therefore costs
an attempt, so a poison event that crashes the process cannot loop forever.
Shutdown releases are the exception and refund the attempt, because the handler
never started.

**Small batches.** Claims, releases, deletes, and enqueue batches are all
capped at small sizes. Every statement stays short, which keeps lock hold times
and transaction sizes small.

**Handlers are detached from shutdown.** Canceling a handler mid side effect
during deploys creates more duplicates and half-finished work than letting it
finish. The drain budget bounds the wait.

**No ordering.** Per-key ordering would need partitioned claiming and would
cut concurrency.

**Type filtering at claim time.** Safe rolling deploys, at the cost of
invisible-until-lag-warning events for types nobody handles.

---

## Known limitations

- **Duplicates are possible** Idempotent handlers are required.
- **Handlers must honor `ctx`.** With no heartbeats, a handler that outlives its lease can run concurrently with a reclaimed attempt.
- **Handler runtime is capped** by the handler timeout.
- **Crashes cost attempts.** Repeated crashes can dead-letter an event that never had a chance to fail normally.
- **A worker that cannot write results keeps claiming.** During a database write outage, handlers still run, their results go unrecorded, and the events are retried after lease expiry, consuming attempts.
- **Unhandled types wait forever.** They are surfaced only as a lag warning and never deleted.
- **No built-in requeue API.** Requeue is not an implemented feature.

---

## Testing

Status: **not yet written.** The suite will be built around the guarantee table
above, so each guarantee maps to at least one test.

| Guarantee              | Verified by |
| ---------------------- | ----------- |
| G1 Atomic enqueue      | TODO        |
| G2 At-least-once       | TODO        |
| G3 One live lease      | TODO        |
| G4 Fenced finalization | TODO        |
| G5 Bounded retries     | TODO        |
| G6 Permanent failures  | TODO        |
| G7 Crash recovery      | TODO        |
| G8 Graceful shutdown   | TODO        |
| G9 Bounded load        | TODO        |
| G10 Bounded storage    | TODO        |
| G11 Visible backlog    | TODO        |

Conventions:

- Unit tests have no database. They cover event validation, config defaulting and validation (including the lease-sizing rule), error formatting, `BindHandler`, permanent-error classification, and backoff.
- Integration tests use `//go:build integration` and the shared Postgres test helper (one container per test binary, one template database cloned per test). Run them with `go test -race -tags=integration ./...`.
- Time-dependent behavior uses internal test hooks with `require.Eventually`, never fixed sleeps.
