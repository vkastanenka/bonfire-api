-- updated_at and next_attempt_at are omitted on purpose: the column defaults
-- (CURRENT_TIMESTAMP) stamp them from the database clock, so every outbox
-- timestamp comes from the same authority.
-- name: OutboxEventCreate :exec
INSERT INTO outbox_events(id, type, payload, max_attempts)
    VALUES (@id::uuid, @type::text, @payload::jsonb, @max_attempts::int);

-- name: OutboxEventCreateBatch :copyfrom
INSERT INTO outbox_events(id, type, payload, max_attempts)
    VALUES ($1, $2, $3, $4);

-- name: OutboxEventDeadLetterExhausted :many
UPDATE
    outbox_events
SET
    dead_lettered_at = now(),
    last_error = CASE WHEN last_error IS NULL THEN
        'lease expired on final attempt'
    ELSE
        LEFT ('lease expired on final attempt; previous error: ' || last_error,
            4096)
    END,
    locked_by = NULL,
    lease_expires_at = NULL,
    updated_at = now()
WHERE
    processed_at IS NULL
    AND dead_lettered_at IS NULL
    AND attempts >= max_attempts
    AND next_attempt_at <= now()
RETURNING
    id,
    type,
    attempts;

-- Lease model: next_attempt_at is the single "when is this row claimable again"
-- clock. A claim pushes it to now() + lease, so a crashed worker's event becomes
-- claimable exactly when its lease lapses. That keeps the claim predicate to one
-- column (no `OR lease_expires_at < now()` branch) and lets one partial index
-- serve both first delivery and crash recovery. lease_expires_at mirrors it
-- while locked_by is set (it is RenewLease's liveness guard and gives operators
-- visibility), so claim and renew MUST write both together; every other
-- transition clears the lease and sets next_attempt_at itself.
-- name: OutboxEventClaimPending :many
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

-- Every statement below that finalizes or extends a lease is guarded by both
-- locked_by and attempts. Claiming increments attempts, so the attempt number
-- acts as a fencing token: a stale run in the same worker process cannot touch
-- a lease that was reclaimed after the first one lapsed.
-- name: OutboxEventMarkProcessed :many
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

-- OutboxEventFail is the single place that decides between retry and
-- dead-letter: permanent errors and exhausted attempts are dead-lettered,
-- everything else is rescheduled after the given delay. It is :many so that a
-- lost lease surfaces as zero rows (no driver-specific "no rows" error) while a
-- successful write returns exactly one row reporting the outcome.
-- name: OutboxEventFail :many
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

-- name: OutboxEventReleaseLease :execrows
UPDATE
    outbox_events
SET
    attempts = GREATEST(attempts - 1, 0),
    next_attempt_at = now(),
    locked_by = NULL,
    lease_expires_at = NULL,
    updated_at = now()
WHERE
    id = @id::uuid
    AND locked_by = @worker_id::uuid
    AND attempts = @attempt::int
    AND processed_at IS NULL;

-- name: OutboxEventDeleteProcessedBatch :execrows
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
SELECT
    id,
    type,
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
SELECT
    count(*)
FROM
    outbox_events
WHERE
    dead_lettered_at IS NOT NULL
    AND (sqlc.narg('event_type')::text IS NULL
        OR type = sqlc.narg('event_type')::text);

-- Dead-lettered rows hold no lease, so requeueing cannot race with a worker's
-- claim. last_error is kept as history until the next failure overwrites it.
-- name: OutboxEventRequeueDeadLetter :execrows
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

-- Bulk version of OutboxEventRequeueDeadLetter, for "I shipped the fix, retry
-- everything of this type". Throughput stays bounded by the worker's MaxWorkers.
-- name: OutboxEventRequeueDeadLetteredByType :execrows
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

