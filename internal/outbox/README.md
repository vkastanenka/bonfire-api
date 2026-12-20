# `internal/outbox`

A Postgres-backed **transactional outbox**. Domain code records an event in the
same database transaction as its state change. A background worker then
delivers each event to a registered handler with **at-least-once** semantics.
No message broker is required.

- **Atomic enqueue:** an event exists if and only if the transaction that wrote it commits.
- **Safe concurrency:** many workers and many instances can run against one table without double-claiming.
- **Self-healing:** crashed workers, stalled handlers, and expired leases recover without operator action.
- **Bounded:** retries are capped, concurrency is capped, and finished rows are deleted by a janitor.

> **Status:** implementation complete. Tests are tracked in [Testing](#testing).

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

Saving a message and then notifying other parts of the system (a Redis publish,
a websocket fan-out, an email) is a **dual write**. If the process crashes
between the two, or the second step fails, the systems disagree, and there is
no transaction that spans Postgres and everything else.

The outbox turns the second write into a row in the same database. The row
commits atomically with the domain change. A separate worker reads committed
rows and performs the side effect, retrying until it succeeds or the retry
budget runs out.

## Usage

### Enqueue (inside the domain transaction)

```go
// Adapt to your store's ExecTx signature. What matters is that Create receives
// the ctx that carries the transaction.
err := store.ExecTx(ctx, func(ctx context.Context) error {
    msg, err := messages.Create(ctx, params)
    if err != nil {
        return err
    }

    ev, err := outbox.New(
        "message.created",
        MessageCreated{MessageID: msg.ID},
        outbox.NewOptions{TraceID: traceID}, // optional
    )
    if err != nil {
        return err // validation failed; nothing was written
    }

    return outboxRepo.Create(ctx, ev) // commits or rolls back with the message
})
```

Use `CreateBatch` to enqueue up to 3 events in one statement (all-or-nothing).
Calling `Create` with the _outer_ context instead of the transaction's context
commits the event independently and silently breaks the atomicity guarantee.

### Run the worker and janitor

```go
repo := outbox.NewRepository(store)

w, err := outbox.NewWorker(repo, outbox.Config{})
if err != nil {
    return err // outbox.ErrConfigInvalid
}
w.RegisterHandler("message.created", outbox.BindHandler(
    func(ctx context.Context, p MessageCreated) error {
        return publishToRedis(ctx, p)
    },
))
w.Start(ctx) // panics if no handlers are registered or if called twice

j, err := outbox.NewJanitor(repo, outbox.JanitorConfig{})
if err != nil {
    return err // outbox.ErrConfigInvalid
}
j.Start(ctx) // panics if called twice

// On shutdown:
sctx, cancel := context.WithTimeout(context.Background(), w.DrainTimeout())
defer cancel()
w.Stop(sctx)
j.Stop(sctx)
```

Register all handlers **before** `Start`. Registering after `Start`, or
registering the same type twice, panics.

---

## Guarantees and non-guarantees

### Guarantees

| #   | Guarantee                                                                                                                                                                                                               | Mechanism                                                                             |
| --- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------- |
| G1  | **Atomic enqueue.** An event is persisted if and only if the caller's transaction commits.                                                                                                                              | `Create` and `CreateBatch` run on the caller's transaction context.                   |
| G2  | **At-least-once delivery.** An event stays claimable until it is processed or dead-lettered. A handler may run more than once for the same event.                                                                       | Events leave the claimable set only through `MarkProcessed` or dead-lettering.        |
| G3  | **One live lease per event.** The database hands out at most one active lease for an event at a time, provided handlers honor their context (see [Writing handlers](#writing-handlers)).                                | `FOR UPDATE SKIP LOCKED`, and the claim pushes `next_attempt_at` to the lease expiry. |
| G4  | **Fenced finalization.** A stale worker cannot overwrite newer state.                                                                                                                                                   | Every finalizing write is conditioned on `(id, locked_by, attempts)`.                 |
| G5  | **Bounded retries.** An event is claimed at most `max_attempts` times (default 12, limit 15), and that count includes attempts that ended in a crash or lease expiry. It is then dead-lettered, never silently dropped. | `attempts < max_attempts` in the claim query, the sweeper, and `MarkFailed`.          |
| G6  | **Permanent failures are not retried.** `ErrFatal` and invalid payloads dead-letter immediately.                                                                                                                        | `isPermanent` plus `MarkFailed(Permanent: true)`.                                     |
| G7  | **Crash recovery.** Events held by a dead worker become claimable again once their lease expires, with no operator action. Events that crashed on their final attempt are dead-lettered by the sweeper.                 | Leases expire by DB clock; sweeper runs every `SweepInterval`.                        |
| G8  | **Graceful shutdown.** In-flight handlers are given time to finish and record their result. Events that were claimed but not started are released and their attempt is refunded.                                        | `Stop`, `DrainTimeout`, `releaseUnstarted`.                                           |
| G9  | **Bounded load.** At most `Concurrency` handlers run per worker, and each claim is sized to the free slots.                                                                                                             | Semaphore, and claim `limit` equals free slots.                                       |
| G10 | **Bounded storage.** Processed and dead-lettered rows are deleted after a retention window, in small batches.                                                                                                           | Janitor.                                                                              |
| G11 | **Visible backlog.** Overdue events, including events of types no handler is registered for, trigger a warning.                                                                                                         | Janitor lag check (`OldestDue` is deliberately not filtered by type).                 |

The right-hand column of this table is the checklist for the test suite. See
[Testing](#testing).

### Non-guarantees

- **Not exactly-once.** Handlers must be idempotent. Duplicates occur after a crash mid-handler, a lost lease, or a failed finalize write.
- **No ordering.** Claims are FIFO by `(next_attempt_at, id)` for fairness, but concurrency, retries, and multiple workers reorder processing. Do not build logic that depends on event order.
- **No latency bound below the poll interval.** Delivery is poll-driven (default 5 s). There is no `LISTEN/NOTIFY`.
- **"Dead-lettered" does not mean "handler never ran."** A crash on the final attempt is dead-lettered by the sweeper even if the side effect happened.
- **No replay beyond retention.** Dead letters are deleted after 7 days by default, and processed rows after 24 hours.
- **No cross-event atomicity.** Each event is claimed, executed, and finalized independently.

---

## Data model and event lifecycle

There is one table, `outbox_events`. There is **no status column**: an event's
state is derived from its timestamps.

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

### Table invariants (enforced by `CHECK` constraints)

- `attempts >= 0`, `attempts <= max_attempts`, and `max_attempts > 0`.
- `locked_by` and `lease_expires_at` are both NULL or both set.
- While leased, `next_attempt_at = lease_expires_at`. This is what makes an expired lease "due" without any extra column.
- An event is never both processed and dead-lettered.
- `type`, `trace_id`, and `last_error` are non-blank and length-limited (100 / 128 / 4096 characters).
- `payload` is not `{}` or `[]` and its text form is under 100 KiB.

### Indexes

Four partial indexes keep the hot queries off the bulk of the table: claim
(pending and claimable), exhausted (awaiting the sweeper), dead-lettered, and
cleanup (processed). Because processed rows are not in the claim index, a large
processed backlog does not slow claiming.

---

## How it works

### Components

| Component                | Responsibility                                                                                        |
| ------------------------ | ----------------------------------------------------------------------------------------------------- |
| `Event`, `New`           | Validate and build an event, serialize the payload                                                    |
| `Repository`             | All SQL access: create, claim, release, finalize, sweep, delete, lag                                  |
| `Worker`                 | Poller, bounded executor, finalization, exhausted-event sweeper                                       |
| `Janitor`                | Retention deletes and lag warnings                                                                    |
| `Handler`, `BindHandler` | Handler contract and typed-payload adapter                                                            |
| Sentinel errors          | `ErrFatal`, `ErrInvalidHandlerPayload`, `ErrLeaseLost`, `ErrConfigInvalid`, and the validation errors |

### 1. Creating events (`New`)

`New` validates **before** anything touches a transaction, so bad input fails
fast and cannot poison a domain transaction:

- Type: non-blank, at most 100 characters (`ErrTypeInvalid`).
- Trace ID: optional, set through `NewOptions`. A blank value (empty or whitespace-only) is treated as absent, which matches the database's non-blank check. Otherwise it is stored as given and must be at most 128 characters (`ErrTraceIDInvalid`).
- `MaxAttempts`: optional, set through `NewOptions`. Zero means the default of 12. Otherwise it must be between 1 and 15 (`ErrMaxAttemptsInvalid`).
- Payload: JSON-marshaled (`ErrPayloadMarshalFailed` on failure), then rejected if it is empty (`{}`, `[]`, `null`; `ErrPayloadEmpty`) or over 16 KiB (`ErrPayloadTooLarge`).
- ID: generated by the database as a UUIDv7 (`uuidv7()`), so IDs are roughly time-ordered.

The Go payload limit (16 KiB) is far below the database limit (100 KiB).
`jsonb`'s text form is longer than compact JSON (it adds spaces after `:` and
`,`), and the gap leaves ample headroom for that expansion.

### 2. Claiming

`ClaimPending` is one SQL statement:

1. A `MATERIALIZED` CTE selects up to `limit` rows that are unprocessed, not dead-lettered, `attempts < max_attempts`, `next_attempt_at <= now()`, and of a type this worker handles, ordered by `(next_attempt_at, id)`, with `FOR UPDATE SKIP LOCKED`.
2. The `UPDATE` sets `locked_by`, sets `lease_expires_at` and `next_attempt_at` to `now() + lease`, and increments `attempts`.

Consequences:

- **No double-claiming.** Concurrent claimers skip rows another transaction has locked. Once committed, the pushed-out `next_attempt_at` makes the row not-due.
- **Expired leases are reclaimed by the same query.** An expired lease has `next_attempt_at` in the past, so it is simply due again. Reclaiming increments `attempts`, which is what invalidates the previous holder's fencing token.
- **Type filtering.** Workers only claim types they have handlers for. This prevents a rolling deploy from running events a not-yet-updated worker does not understand. The cost is that events of a type nobody handles stay pending indefinitely, which the janitor's lag warning exposes.
- **Statement start time.** The claim is a single autocommit statement, so `now()` reflects the statement rather than an earlier `BEGIN`. Run it on the pool, not inside a transaction.
- **Batch limits.** `limit` must be at most 12 (`ErrBatchTooLarge`), and the lease duration must be positive (`ErrLeaseDurationInvalid`).

### 3. Fencing token

Every finalizing write (`MarkProcessed`, `MarkFailed`, `ReleaseBatch`) is
conditioned on `id`, `locked_by`, and `attempts`. Including `attempts` matters:
the _same_ worker can reclaim the _same_ event after its lease lapses. The
worker ID alone would not distinguish the old attempt from the new one, but the
attempt number does.

`MarkProcessed` and `MarkFailed` return `ErrLeaseLost` when no row matches
(reclaimed, dead-lettered, or already finalized). `ReleaseBatch` instead returns
how many leases it released and skips the ones already lost.

The fence does **not** check lease expiry. A handler that finishes after its
lease lapsed can still record its result, as long as nobody has reclaimed the
event in the meantime.

### 4. Executing

`drain` runs on the single poller goroutine:

- It sizes each claim to the free semaphore slots, so dispatch never blocks.
- Every time a handler finishes, it frees its slot and sends a wake signal to the poller, which claims again immediately instead of waiting for the next tick. A backlog therefore drains at full speed.
- Each event runs in its own goroutine. Panics are recovered and treated as transient failures.

Each handler runs with:

- A context **detached from shutdown cancellation**, so in-flight work is not aborted mid side effect during `Stop`.
- A `HandlerTimeout` deadline (default 15 s).
- `EventInfo` (ID, type, attempt, trace ID) available through `EventInfoFrom(ctx)`.

### 5. Lease sizing (no heartbeats)

The worker does not renew leases. Instead, `Config` validation enforces that

```
LeaseDuration >= HandlerTimeout + finalizeTimeout (5 s)
```

so a handler that honors its context always finishes and records its result
before its lease can lapse. With the defaults, that is a 15 s handler budget
inside a 30 s lease.

A handler that ignores its context and runs past the lease can be reclaimed and
run again concurrently. This is the one way two executions can overlap (see G3
and [Writing handlers](#writing-handlers)).

### 6. Finalizing

| Handler outcome                                  | Action                                                                                |
| ------------------------------------------------ | ------------------------------------------------------------------------------------- |
| Returns `nil`                                    | `MarkProcessed`, which also records end-to-end latency                                |
| Returns an error                                 | `MarkFailed`: reschedule with backoff, or dead-letter if attempts are used up         |
| Returns `ErrFatal` or `ErrInvalidHandlerPayload` | `MarkFailed` with `Permanent`, dead-lettered immediately                              |
| Panics                                           | Recovered, `MarkFailed` as a transient error                                          |
| The finalize write returns `ErrLeaseLost`        | Logged as a warning, no change. The event was reclaimed and the newer attempt owns it |
| The finalize write fails for another reason      | Logged as an error. The lease eventually expires and the event is retried             |

Finalization uses a context detached from shutdown, with a 5 s timeout, so a
handler that already finished still records its result while the worker stops.

### 7. Retry and backoff

Delay after a failed attempt is capped exponential backoff (`util.Backoff`)
with a 1 s base and a 1 h cap. The ceiling doubles each attempt:

| Failed attempt | 1   | 2   | 3   | 4   | 5   | 6   | 7   | 8    | 9    | 10   | 11    | 12            |
| -------------- | --- | --- | --- | --- | --- | --- | --- | ---- | ---- | ---- | ----- | ------------- |
| Delay ceiling  | 1s  | 2s  | 4s  | 8s  | 16s | 32s | 64s | 128s | 256s | 512s | 1024s | dead-lettered |

With defaults (12 attempts), an event that always fails is dead-lettered after
at most about **34 minutes** of cumulative backoff (the sum of the ceilings,
2047 s), and less if the backoff applies jitter. This is derived from the
schedule above, not measured. The 1 h cap only matters if you raise
`max_attempts` above the default.

Lease-expiry retries (crash, stall) skip backoff: the event is simply due again
when its lease lapses.

### 8. Sweeper

Claims require `attempts < max_attempts`, so an event that burned its final
attempt without being finalized (a crash, or a stalled handler) can never be
claimed again. The sweeper, which runs every `SweepInterval` (default 30 s),
finds unprocessed, undead-lettered rows with `attempts >= max_attempts` whose
lease has expired, dead-letters them, and records `lease expired on final
attempt` (plus the previous error, truncated) in `last_error`.

Only expired leases match, so a live final attempt is never touched. Clearing
`locked_by` also fences out any late finalize from the original worker.
Concurrent sweepers split the backlog with `SKIP LOCKED`. Each sweep handles up
to 10 events per statement and repeats until a batch comes back short.

### 9. Graceful shutdown

`Stop` cancels the poller and sweeper, then waits for in-flight handlers and
their finalization, bounded by the caller's context. `DrainTimeout()` returns a
recommended budget: the longer of "handler timeout + finalize timeout" and
"claim timeout + finalize timeout".

- A claim that is in flight when shutdown starts is allowed to finish. If the context is canceled before dispatch, the claimed events are released with their attempts refunded (`ReleaseBatch`), so an aborted claim does not burn retries.
- If `Stop` times out, or the process is killed, leases simply expire and the events are reclaimed. Each costs one attempt (G5 still holds).

### 10. Janitor

Every `Interval` (default 5 min; the first sweep runs one interval after
`Start`), the janitor:

1. **Checks lag first**, so a long purge cannot delay the warning. It warns if the most overdue claimable event is at least 5 minutes late. The warning repeats on every sweep while the lag persists.
2. **Purges processed** events older than 24 h and **dead-lettered** events older than 7 d (by `dead_lettered_at`).

Purging deletes in batches of 12, each statement with a 5 s timeout, and keeps
going until a batch comes back short (the backlog is cleared), an error occurs,
or the context is canceled. Each statement is short, so no single transaction
holds locks for long. The janitor logs how many rows it purged per kind. It
never deletes unprocessed events and is safe to run on every instance.

### 11. Clocks

Lease expiry, backoff scheduling, and retention all use the **database**
`now()`, so clock skew between application hosts is irrelevant. The worker keeps
no local lease timers.

---

## Writing handlers

A handler is `func(ctx context.Context, payload []byte) error`, or use
`BindHandler` for a typed payload.

1. **Be idempotent.** Delivery is at-least-once. Use `EventInfoFrom(ctx).ID` as an idempotency key in the downstream system. Do not rely on the outbox table for deduplication: processed rows are deleted after 24 h by default.
2. **Honor `ctx`.** It is canceled on `HandlerTimeout`. Because leases are not renewed, a handler that ignores cancellation and outlives its lease can overlap with a reclaimed attempt.
3. **Choose the return value deliberately.**
   - `nil`: success.
   - Any other error: transient, retried with backoff.
   - An error wrapping `outbox.ErrFatal`: permanent, dead-lettered immediately. Use it for failures retrying cannot fix.
   - `BindHandler` wraps JSON decode errors in `ErrInvalidHandlerPayload`, which is permanent.
4. **Keep it short.** The default `HandlerTimeout` is 15 s, and `LeaseDuration` must always be at least 5 s longer. For long work, hand off to something durable and return.
5. **One handler per type.** A worker only claims types it has handlers for.

---

## Configuration

A zero field takes its default. A negative value is rejected with
`ErrConfigInvalid`.

### `Config` (worker)

| Field            | Default | Notes                                                                 |
| ---------------- | ------- | --------------------------------------------------------------------- |
| `PollInterval`   | 5 s     | Upper bound on pickup latency when idle                               |
| `LeaseDuration`  | 30 s    | Must be at least `HandlerTimeout` + 5 s, otherwise `ErrConfigInvalid` |
| `HandlerTimeout` | 15 s    | Per-handler context deadline                                          |
| `Concurrency`    | 2       | Max concurrent handlers per worker. Must be between 1 and 12          |
| `SweepInterval`  | 30 s    | Exhausted-event sweeper                                               |

### `JanitorConfig`

| Field                 | Default |
| --------------------- | ------- |
| `Interval`            | 5 min   |
| `ProcessedRetention`  | 24 h    |
| `DeadLetterRetention` | 7 d     |

### Per-event and internal constants

| Setting                                      | Value                |
| -------------------------------------------- | -------------------- |
| `max_attempts` (per event, via `NewOptions`) | default 12, limit 15 |
| Payload size (Go / database)                 | 16 KiB / 100 KiB     |
| Type / trace ID / `last_error` length        | 100 / 128 / 4096     |
| `CreateBatch` size                           | at most 3            |
| Claim / release / delete batch size          | at most 12           |
| Sweeper batch size                           | 10                   |
| Claim / finalize / sweep timeouts            | 5 s / 5 s / 5 s      |
| Retry backoff                                | 1 s base, 1 h cap    |
| Janitor statement timeout                    | 5 s                  |
| Lag warning threshold                        | 5 min                |

---

## Operating it

### What to watch (structured logs)

| Message                                                                                     | Meaning                                                                                                                                                        |
| ------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `outbox event dead lettered` (error)                                                        | Retries exhausted, permanent failure, or lease expired on the final attempt. Check `error` / `last_error`                                                      |
| `outbox event failed; retry scheduled` (warn)                                               | Normal transient failure                                                                                                                                       |
| `outbox handler panicked` (error)                                                           | A handler panicked. It is recorded as a transient failure                                                                                                      |
| `failed to mark outbox event processed` / `failed to record outbox failure` (warn or error) | The result could not be written. Warn means `ErrLeaseLost` (the event was reclaimed). Error means a database problem, so expect a retry and possible duplicate |
| `failed to claim outbox events` (error)                                                     | The claim query failed. The next poll tick retries                                                                                                             |
| `failed to release unstarted outbox events; leases will expire` (error)                     | Shutdown release failed. The events are reclaimed after lease expiry                                                                                           |
| `outbox event overdue` (warn)                                                               | Nothing is draining. Workers are down, the database is unreachable, or a type has no handler                                                                   |
| `failed to purge outbox events` (error)                                                     | Janitor cleanup failed. Check the database                                                                                                                     |
| `outbox worker shutdown timed out` / `outbox janitor shutdown timed out` (warn)             | `Stop` ran out of time. Raise the shutdown budget or check for stuck handlers                                                                                  |

### Inspecting dead letters

```sql
SELECT id, type, attempts, max_attempts, last_error, trace_id, dead_lettered_at
FROM outbox_events
WHERE dead_lettered_at IS NOT NULL
ORDER BY dead_lettered_at DESC
LIMIT 50;
```

### Manual requeue (runbook, not yet automated or tested)

```sql
UPDATE outbox_events
SET dead_lettered_at = NULL,
    attempts = 0,
    next_attempt_at = now(),
    updated_at = now()
WHERE id = $1
  AND dead_lettered_at IS NOT NULL
  AND processed_at IS NULL;
```

Fix the underlying cause first, and only requeue before the 7-day retention
deletes the row.

---

## Design decisions

**Lease-based claiming instead of a status column.** A `processing` status
needs a separate "stuck" detector. Here a lease is just `next_attempt_at` pushed
into the future, so crash recovery is built into the claim query. A dead
worker's events become due when the lease lapses.

**Fixed leases instead of heartbeats.** Renewing leases would allow long
handlers, but adds a goroutine per event, a renewal write path, and a second
failure mode to reason about. Instead, config validation guarantees the lease
outlasts `HandlerTimeout` plus finalization. The cost is that handlers are
capped at `HandlerTimeout`, and long work must be handed off.

**Attempt number in the fencing token.** Fencing on worker ID alone cannot
tell a worker's old attempt from its own reclaim. The attempt number makes
every finalizing write unambiguous.

**Attempts are incremented at claim time.** A crash mid-handler therefore costs
an attempt, so a poison event that crashes the process cannot loop forever.
Shutdown releases are the exception and refund the attempt, because the handler
never started.

**Small batches.** Claims, releases, and deletes are capped at 12 rows, and
enqueue batches at 3. Every statement stays short, which keeps lock hold times
and transaction sizes small.

**Polling, not `LISTEN/NOTIFY`.** Polling with `SKIP LOCKED` is simple,
reliable, and works through connection poolers. The costs are up-to-5 s pickup
latency when idle and a constant light query load. Latency-sensitive handlers
can lower `PollInterval`. `NOTIFY` as a wake-up hint (with polling as the
fallback) is a possible later addition.

**Handlers are detached from shutdown.** Canceling a handler mid side effect
during deploys creates more duplicates and half-finished work than letting it
finish. `DrainTimeout` bounds the wait.

**No ordering.** Per-key ordering would need partitioned claiming and would
cut concurrency. If a consumer needs order, put a sequence number in the
payload and let the consumer enforce it.

**Type filtering at claim time.** Safe rolling deploys, at the cost of
invisible-until-lag-warning events for types nobody handles.

**One table, no external broker.** The point of the pattern is transactional
enqueue. Throughput is bounded by what Postgres handles for a claim and update
per event, which is ample for this application.

---

## Known limitations

- **Poll latency.** Idle pickup latency is up to `PollInterval` (5 s by default). That is fine for durable side effects but too slow to put on a real-time chat path. Lower the interval for that handler, or publish real-time fan-out directly and use the outbox for durable follow-up work.
- **Duplicates are possible** (see non-guarantees). Idempotent handlers are required.
- **Handlers must honor `ctx`.** With no heartbeats, a handler that outlives its lease can run concurrently with a reclaimed attempt.
- **Handler runtime is capped** at `HandlerTimeout` (15 s by default).
- **Crashes cost attempts.** Repeated crashes can dead-letter an event that never had a chance to fail normally.
- **A worker that cannot write results keeps claiming.** During a database write outage, handlers still run, their results go unrecorded, and the events are retried after lease expiry, consuming attempts.
- **Reclaimed failures are not recorded.** If a handler fails after its event was reclaimed, the failure write is fenced out and `last_error` is not updated.
- **Unhandled types wait forever.** They are surfaced only as a lag warning and never deleted.
- **No built-in requeue API.** Requeue is a manual SQL runbook.
- **Observability is logs only.** There are no metrics yet. Latency and lag exist as log fields.
- **Single table, no priorities, no multi-tenancy fairness.**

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

- Unit tests have no database. They cover `New` validation, config `withDefaults` (including the lease-sizing rule), `formatLastError`, `BindHandler`, `isPermanent`, and backoff.
- Integration tests use `//go:build integration` and the `pgtest` helper (one container per test binary, one template database cloned per test). Run them with `go test -race -tags=integration ./...`.
- Time-dependent behavior uses the config test hooks (`backoff`, `afterClaim`) with `require.Eventually`, never fixed sleeps.
