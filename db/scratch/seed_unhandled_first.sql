TRUNCATE outbox_events;

INSERT INTO outbox_events(id, type, payload, max_attempts, next_attempt_at)
SELECT
    gen_random_uuid(),
    'unhandled',
    '{"a":1}',
    12,
    now() - interval '1 hour' +(g * interval '1 millisecond')
FROM
    generate_series(1, 100000) g;

INSERT INTO outbox_events(id, type, payload, max_attempts, next_attempt_at)
SELECT
    gen_random_uuid(),
    'email',
    '{"a":1}',
    12,
    now() - interval '1 minute' +(g * interval '1 millisecond')
FROM
    generate_series(1, 10) g;

VACUUM ANALYZE outbox_events;

