BEGIN;
EXPLAIN (
    ANALYZE,
    BUFFERS
) WITH target_events AS MATERIALIZED (
    SELECT
        id
    FROM
        outbox_events
    WHERE
        processed_at IS NULL
        AND dead_lettered_at IS NULL
        AND attempts < max_attempts
        AND next_attempt_at <= now()
        AND type = ANY (ARRAY['email', 'sms']::text[])
    ORDER BY
        next_attempt_at,
        id
    LIMIT 4
    FOR UPDATE
        SKIP LOCKED)
UPDATE
    outbox_events o
SET
    locked_by = gen_random_uuid(),
    lease_expires_at = now() + make_interval(secs => 30),
    next_attempt_at = now() + make_interval(secs => 30),
    attempts = o.attempts + 1,
    updated_at = now()
FROM
    target_events t
WHERE
    o.id = t.id
RETURNING
    o.*;
ROLLBACK;

