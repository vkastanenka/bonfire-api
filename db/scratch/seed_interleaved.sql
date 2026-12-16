TRUNCATE outbox_events;

INSERT INTO outbox_events(id, type, payload, max_attempts, next_attempt_at)
SELECT
    gen_random_uuid(),
    CASE WHEN g % 10000 = 0 THEN
        'email'
    ELSE
        'unhandled'
    END,
    '{"a":1}',
    12,
    now() - interval '1 hour' +(g * interval '1 millisecond')
FROM
    generate_series(1, 100000) g;

VACUUM ANALYZE outbox_events;

