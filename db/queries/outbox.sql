-- name: OutboxEventCreate :exec
INSERT INTO outbox_events(id, type, payload, created_at, updated_at, next_attempt_at, max_attempts)
    VALUES (@id::uuid, @type::text, @payload::jsonb, @created_at::timestamptz, @updated_at::timestamptz, @next_attempt_at::timestamptz, @max_attempts::int);

-- name: OutboxEventCreateBatch :copyfrom
INSERT INTO outbox_events(id, type, payload, created_at, updated_at, next_attempt_at, max_attempts)
    VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: OutboxEventDeadLetterExhausted :execrows
UPDATE
    outbox_events
SET
    dead_lettered_at = now(),
    last_error = COALESCE(last_error, 'lease expired on final attempt'),
    locked_by = NULL,
    lease_expires_at = NULL,
    updated_at = now()
WHERE
    processed_at IS NULL
    AND dead_lettered_at IS NULL
    AND attempts >= max_attempts
    AND next_attempt_at <= now();

-- name: OutboxEventClaimPending :many
WITH target_events AS (
    SELECT
        id
    FROM
        outbox_events
    WHERE
        processed_at IS NULL
        AND dead_lettered_at IS NULL
        AND attempts < max_attempts
        AND next_attempt_at <= now()
        AND type = ANY (@types::text[])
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

-- name: OutboxEventMarkProcessed :execrows
UPDATE
    outbox_events
SET
    processed_at = @now::timestamptz,
    locked_by = NULL,
    lease_expires_at = NULL,
    updated_at = @now::timestamptz
WHERE
    id = @id::uuid
    AND locked_by = @worker_id::uuid
    AND processed_at IS NULL;

-- name: OutboxEventFail :execrows
UPDATE
    outbox_events
SET
    next_attempt_at = @next_attempt_at::timestamptz,
    last_error = sqlc.narg('last_error')::text,
    dead_lettered_at = CASE WHEN @permanent::boolean
        OR attempts >= max_attempts THEN
        @now::timestamptz
    ELSE
        NULL
    END,
    locked_by = NULL,
    lease_expires_at = NULL,
    updated_at = @now::timestamptz
WHERE
    id = @id::uuid
    AND locked_by = @worker_id::uuid
    AND processed_at IS NULL;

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
    AND processed_at IS NULL
    AND lease_expires_at > now();

-- name: OutboxEventReleaseLease :execrows
UPDATE
    outbox_events
SET
    attempts = GREATEST(attempts - 1, 0),
    next_attempt_at = @now::timestamptz,
    locked_by = NULL,
    lease_expires_at = NULL,
    updated_at = @now::timestamptz
WHERE
    id = @id::uuid
    AND locked_by = @worker_id::uuid
    AND processed_at IS NULL;

-- name: OutboxEventRequeueDeadLetter :execrows
UPDATE
    outbox_events
SET
    dead_lettered_at = NULL,
    attempts = 0,
    next_attempt_at = now(),
    updated_at = now()
WHERE
    id = @id::uuid
    AND dead_lettered_at IS NOT NULL;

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

