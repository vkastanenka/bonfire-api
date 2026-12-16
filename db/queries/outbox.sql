-- name: OutboxEventCreate :exec
-- Inserts one pending event, due immediately (next_attempt_at defaults to now).
INSERT INTO outbox_events(id, max_attempts, type, trace_id, payload)
    VALUES (@id::uuid, @max_attempts::int, @type::text, sqlc.narg('trace_id')::text, @payload::jsonb);

-- name: OutboxEventCreateBatch :copyfrom
-- Inserts many pending events in one COPY round trip. All rows succeed or fail
-- together; a duplicate id or CHECK violation aborts the whole batch.
INSERT INTO outbox_events(id, max_attempts, type, trace_id, payload)
    VALUES ($1, $2, $3, $4, $5);

-- name: OutboxEventDeadLetterExhausted :many
-- Dead letters up to limit_val events that used their final attempt but were
-- never finalized. Claims require attempts < max_attempts, so these rows can
-- never be claimed again. Only expired leases match, so a live final attempt
-- is never touched. Clearing locked_by fences out any late finalize from the
-- original worker. FOR UPDATE SKIP LOCKED lets concurrent sweeps split the backlog.
WITH targets AS (
    SELECT
        id
    FROM
        outbox_events
    WHERE
        processed_at IS NULL
        AND dead_lettered_at IS NULL
        AND attempts >= max_attempts
        AND next_attempt_at <= now()
    ORDER BY
        next_attempt_at
    LIMIT @limit_val::int
    FOR UPDATE
        SKIP LOCKED)
UPDATE
    outbox_events o
SET
    dead_lettered_at = now(),
    last_error = CASE WHEN o.last_error IS NULL THEN
        'lease expired on final attempt'
    ELSE
        LEFT ('lease expired on final attempt; previous error: ' || o.last_error,
            4096)
    END,
    locked_by = NULL,
    lease_expires_at = NULL,
    updated_at = now()
FROM
    targets t
WHERE
    o.id = t.id
RETURNING
    o.id,
    o.type,
    o.trace_id,
    o.attempts,
    o.max_attempts,
    o.last_error,
    EXTRACT(EPOCH FROM (now() - o.created_at))::float8 AS age_seconds;

-- name: OutboxEventClaimPending :many
-- Claims up to limit_val due events matching types for worker_id in FIFO
-- (next_attempt_at, id) order. Active leases push next_attempt_at into the
-- future and skip locked rows (FOR UPDATE SKIP LOCKED); expired leases become
-- due and are reclaimed, fencing out prior owners via locked_by and attempts.
-- MATERIALIZED prevents re-evaluating the locking CTE. Filtering by types
-- avoids dead-lettering unknown event types during rolling deploys.
WITH target_events AS MATERIALIZED (
    SELECT
        id
    FROM
        outbox_events
    WHERE
        processed_at IS NULL
        AND dead_lettered_at IS NULL
        AND attempts < max_attempts
        AND next_attempt_at <= now(
)
        AND type = ANY (
            @types::text[]
)
    ORDER BY
        next_attempt_at,
        id
    LIMIT @limit_val::int
    FOR UPDATE
        SKIP LOCKED)
UPDATE
    outbox_events o
SET
    locked_by = @worker_id::uuid,
    lease_expires_at = now() + make_interval(secs => @lease_seconds::float8),
    next_attempt_at = now() + make_interval(secs => @lease_seconds::float8),
    attempts = o.attempts + 1,
    updated_at = now()
FROM
    target_events t
WHERE
    o.id = t.id
RETURNING
    o.*;

-- name: OutboxEventMarkProcessed :many
-- Marks a claimed event processed and returns its end-to-end latency in seconds
-- (processed_at - created_at). Fenced by id, locked_by and attempts, so only the
-- current lease holder at the claimed attempt can finish it. Zero rows means the
-- lease was lost.
UPDATE
    outbox_events
SET
    processed_at = now(),
    locked_by = NULL,
    lease_expires_at = NULL,
    updated_at = now()
WHERE
    id = @id::uuid
    AND locked_by = @worker_id::uuid
    AND attempts = @attempt::int
    AND processed_at IS NULL
RETURNING
    EXTRACT(EPOCH FROM (processed_at - created_at))::float8 AS latency_seconds;

-- name: OutboxEventFail :many
-- Records a failed attempt and releases the lease. The event is retried at
-- now() + retry_delay_seconds, unless the failure is permanent or attempts has
-- reached max_attempts, in which case it is dead lettered. last_error is
-- overwritten with the latest error. Returns whether the event was dead lettered.
UPDATE
    outbox_events
SET
    next_attempt_at = now() + make_interval(secs => @retry_delay_seconds::float8),
    last_error = sqlc.narg('last_error')::text,
    dead_lettered_at = CASE WHEN @permanent::boolean
        OR attempts >= max_attempts THEN
        now()
    ELSE
        NULL
    END,
    locked_by = NULL,
    lease_expires_at = NULL,
    updated_at = now()
WHERE
    id = @id::uuid
    AND locked_by = @worker_id::uuid
    AND attempts = @attempt::int
    AND processed_at IS NULL
RETURNING (dead_lettered_at IS NOT NULL)::boolean AS dead_lettered;

-- name: OutboxEventRenewLease :execrows
-- Extends a held lease by lease_seconds from now (heartbeat). Moves
-- lease_expires_at and next_attempt_at together, as the table CHECK requires.
-- Fenced like MarkProcessed, and also requires the lease to be unexpired so a
-- lapsed lease cannot be revived. Zero rows affected means the lease was lost.
UPDATE
    outbox_events
SET
    lease_expires_at = now() + make_interval(secs => @lease_seconds::float8),
    next_attempt_at = now() + make_interval(secs => @lease_seconds::float8),
    updated_at = now()
WHERE
    id = @id::uuid
    AND locked_by = @worker_id::uuid
    AND attempts = @attempt::int
    AND processed_at IS NULL
    AND lease_expires_at > now();

-- name: OutboxEventReleaseLeaseBatch :execrows
-- Hands back leases for events claimed but never started (shutdown during a
-- claim), restoring one attempt each so the aborted claim does not burn a retry.
-- ids and attempts are parallel arrays paired by position. Each row is fenced by
-- id, locked_by and attempt, so a lease already lost and reclaimed is skipped.
-- Returns how many leases were released.
UPDATE
    outbox_events o
SET
    attempts = GREATEST(o.attempts - 1, 0),
    next_attempt_at = now(),
    locked_by = NULL,
    lease_expires_at = NULL,
    updated_at = now()
FROM (
    SELECT
        i.id,
        a.attempt
    FROM
        unnest(@ids::uuid[])
        WITH ORDINALITY AS i(id, n)
        JOIN unnest(@attempts::int[])
        WITH ORDINALITY AS a(attempt, n)
        USING (n)) AS l
WHERE
    o.id = l.id
    AND o.locked_by = @worker_id::uuid
    AND o.attempts = l.attempt
    AND o.processed_at IS NULL;

-- name: OutboxEventDeleteProcessedBatch :execrows
-- Deletes up to limit_val processed events older than retention_seconds, oldest
-- first. SKIP LOCKED keeps overlapping janitors from blocking each other, and the
-- limit keeps each transaction short. Returns the number deleted; a full batch
-- means more may remain.
WITH targets AS (
    SELECT
        id
    FROM
        outbox_events
    WHERE
        processed_at IS NOT NULL
        AND processed_at < now() - make_interval(secs => @retention_seconds::float8)
    ORDER BY
        processed_at,
        id
    LIMIT @limit_val::int
    FOR UPDATE
        SKIP LOCKED)
DELETE FROM outbox_events o USING targets t
WHERE o.id = t.id;

-- name: OutboxEventDeleteDeadLetteredBatch :execrows
-- Same as OutboxEventDeleteProcessedBatch, but for dead lettered events, aged by
-- dead_lettered_at. Retention should be long enough to inspect and requeue them.
WITH targets AS (
    SELECT
        id
    FROM
        outbox_events
    WHERE
        dead_lettered_at IS NOT NULL
        AND dead_lettered_at < now() - make_interval(secs => @retention_seconds::float8)
    ORDER BY
        dead_lettered_at,
        id
    LIMIT @limit_val::int
    FOR UPDATE
        SKIP LOCKED)
DELETE FROM outbox_events o USING targets t
WHERE o.id = t.id;

-- name: OutboxEventOldestDueLag :one
-- Returns how many seconds the oldest claimable event has been overdue, or 0 if
-- none is. Counts events that are due and still have attempts left, including
-- expired leases (a stuck worker) but not live ones. Exhausted events are the
-- sweeper's concern. Deliberately not filtered by type, so events no running
-- binary handles also show up as lag.
SELECT
    COALESCE(EXTRACT(EPOCH FROM (now() - MIN(next_attempt_at))), 0)::float8 AS lag_seconds
FROM
    outbox_events
WHERE
    processed_at IS NULL
    AND dead_lettered_at IS NULL
    AND attempts < max_attempts
    AND next_attempt_at <= now();

-- name: OutboxEventListDeadLettered :many
-- Lists dead lettered events, newest first, optionally filtered by type. Omits
-- payload, since this is for inspection rather than reprocessing.
SELECT
    id,
    type,
    trace_id,
    attempts,
    max_attempts,
    last_error,
    created_at,
    dead_lettered_at
FROM
    outbox_events
WHERE
    dead_lettered_at IS NOT NULL
    AND (sqlc.narg('event_type')::text IS NULL
        OR type = sqlc.narg('event_type')::text)
ORDER BY
    dead_lettered_at DESC,
    id DESC
LIMIT @limit_val::int;

-- name: OutboxEventCountDeadLettered :one
-- Counts dead lettered events, optionally filtered by type, using the same
-- filter as OutboxEventListDeadLettered.
SELECT
    count(*)
FROM
    outbox_events
WHERE
    dead_lettered_at IS NOT NULL
    AND (sqlc.narg('event_type')::text IS NULL
        OR type = sqlc.narg('event_type')::text);

-- name: OutboxEventRequeueDeadLetter :execrows
-- Returns one dead lettered event to the queue: clears dead_lettered_at, resets
-- attempts to 0 and makes it due now. last_error is kept for history. Only
-- affects rows that are dead lettered, so zero rows means no such event.
UPDATE
    outbox_events
SET
    dead_lettered_at = NULL,
    attempts = 0,
    next_attempt_at = now(),
    updated_at = now()
WHERE
    dead_lettered_at IS NOT NULL
    AND id = @id::uuid;

-- name: OutboxEventRequeueDeadLetteredByType :execrows
-- Requeues every dead lettered event of one type, with the same reset as
-- OutboxEventRequeueDeadLetter. Unbounded: all matching rows become due at once.
-- Returns the number requeued.
UPDATE
    outbox_events
SET
    dead_lettered_at = NULL,
    attempts = 0,
    next_attempt_at = now(),
    updated_at = now()
WHERE
    dead_lettered_at IS NOT NULL
    AND type = @event_type::text;

