-- name: OutboxEventCreate :exec
INSERT INTO outbox_events(max_attempts, type, trace_id, payload)
    VALUES (@max_attempts::int, @type::text, sqlc.narg('trace_id')::text, @payload::jsonb);

-- name: OutboxEventCreateMany :copyfrom
INSERT INTO outbox_events(max_attempts, type, trace_id, payload)
    VALUES ($1, $2, $3, $4);

-- name: OutboxEventClaimPending :many
-- Leases due events, oldest first. Expired leases are due again, so they are
-- reclaimed; the attempts increment fences out the previous owner.
WITH due AS MATERIALIZED (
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
    due d
WHERE
    o.id = d.id
RETURNING
    o.*;

-- name: OutboxEventRenewLease :execrows
-- Extends a lease still held by this worker and attempt. Zero rows means it
-- was lost.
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

-- name: OutboxEventReleaseMany :execrows
-- Releases unstarted leases and restores one attempt each. Rows are fenced by
-- id, locked_by and attempt, so leases already lost are skipped. ids and
-- attempts are paired by position.
UPDATE
    outbox_events o
SET
    attempts = o.attempts - 1,
    next_attempt_at = now(),
    locked_by = NULL,
    lease_expires_at = NULL,
    updated_at = now()
FROM (
    SELECT
        unnest(@ids::uuid[]) AS id,
        unnest(@attempts::int[]) AS attempt) AS l
WHERE
    o.id = l.id
    AND o.locked_by = @worker_id::uuid
    AND o.attempts = l.attempt
    AND o.processed_at IS NULL;

-- name: OutboxEventMarkProcessed :one
-- Marks a leased event processed and returns its latency in seconds. Fenced by
-- id, locked_by and attempts; an expired lease still counts if no one has
-- reclaimed the event. No row means the lease was lost.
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

-- name: OutboxEventMarkFailed :one
-- Records a failed attempt and releases the lease. Retries after
-- retry_delay_seconds, or dead letters the event if the failure is permanent or
-- attempts are exhausted. Fenced by id, locked_by and attempts. Returns whether
-- it was dead lettered; no row means the lease was lost.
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

-- name: OutboxEventDeadLetterExhausted :many
-- Dead letters events that used their final attempt and were never finalized.
-- Claims require attempts < max_attempts, so these can never run again. Only
-- expired leases match. Clearing locked_by fences out late finalizers.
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
-- dead_lettered_at.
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

-- name: OutboxEventOldestDue :many
-- Returns the most overdue claimable event, or no rows if nothing is due.
-- Deliberately not filtered by type, so unhandled types show up.
SELECT
    type,
    EXTRACT(EPOCH FROM (now() - next_attempt_at))::float8 AS lag_seconds
FROM
    outbox_events
WHERE
    processed_at IS NULL
    AND dead_lettered_at IS NULL
    AND attempts < max_attempts
    AND next_attempt_at <= now()
ORDER BY
    next_attempt_at,
    id
LIMIT 1;

