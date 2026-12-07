-- name: OutboxEventCreate :exec
INSERT INTO outbox_events(id, type, payload, updated_at, next_attempt_at, attempts, max_attempts)
    VALUES (@id::uuid, @type::text, @payload::jsonb, @updated_at::timestamptz, @next_attempt_at::timestamptz, @attempts::int, @max_attempts::int);

-- name: OutboxEventCreateBatch :copyfrom
INSERT INTO outbox_events(id, type, payload, updated_at, next_attempt_at, attempts, max_attempts)
    VALUES ($1, $2, $3, $4, $5, $6, $7);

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
        AND next_attempt_at <= @now::timestamptz
        AND (lease_expires_at IS NULL
            OR lease_expires_at < @now::timestamptz)
    ORDER BY
        next_attempt_at,
        lease_expires_at NULLS FIRST,
        id
    LIMIT @limit_val::int
    FOR UPDATE
        SKIP LOCKED)
UPDATE
    outbox_events o
SET
    locked_by = @worker_id::uuid,
    lease_expires_at = @lease_expires_at::timestamptz,
    attempts = o.attempts + 1,
    updated_at = @now::timestamptz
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
    processed_at = @processed_at::timestamptz,
    locked_by = NULL,
    lease_expires_at = NULL,
    updated_at = @updated_at::timestamptz
WHERE
    id = @id::uuid
    AND locked_by = @worker_id::uuid
    AND processed_at IS NULL;

-- name: OutboxEventMarkFailure :execrows
UPDATE
    outbox_events
SET
    attempts = @attempts::integer,
    next_attempt_at = @next_attempt_at::timestamptz,
    last_error = sqlc.narg('last_error')::text,
    locked_by = NULL,
    lease_expires_at = NULL,
    updated_at = @updated_at::timestamptz
WHERE
    id = @id::uuid
    AND locked_by = @worker_id::uuid
    AND processed_at IS NULL;

-- name: OutboxEventMarkDeadLetter :execrows
UPDATE
    outbox_events
SET
    attempts = max_attempts,
    dead_lettered_at = @dead_lettered_at::timestamptz,
    last_error = sqlc.narg('last_error')::text,
    locked_by = NULL,
    lease_expires_at = NULL,
    updated_at = @updated_at::timestamptz
WHERE
    id = @id::uuid
    AND locked_by = @worker_id::uuid
    AND processed_at IS NULL;

-- name: OutboxEventRenewLease :execrows
UPDATE
    outbox_events
SET
    lease_expires_at = @lease_expires_at::timestamptz,
    updated_at = @now::timestamptz
WHERE
    id = @id::uuid
    AND locked_by = @worker_id::uuid
    AND lease_expires_at > @now::timestamptz;

-- name: OutboxEventReleaseLease :execrows
UPDATE
    outbox_events
SET
    locked_by = NULL,
    lease_expires_at = NULL,
    updated_at = @updated_at::timestamptz
WHERE
    id = @id::uuid
    AND locked_by = @worker_id::uuid
    AND processed_at IS NULL;

-- name: OutboxEventDeleteProcessedBatch :execrows
WITH targets AS (
    SELECT
        id
    FROM
        outbox_events
    WHERE
        processed_at IS NOT NULL
        AND processed_at < @before::timestamptz
    ORDER BY
        processed_at ASC,
        id ASC
    LIMIT @limit_val::int)
DELETE FROM outbox_events o USING targets t
WHERE o.id = t.id;

