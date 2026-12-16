DROP INDEX IF EXISTS idx_outbox_events_claim;

CREATE INDEX idx_outbox_events_claim ON outbox_events(type, next_attempt_at, id)
WHERE
    processed_at IS NULL AND dead_lettered_at IS NULL AND attempts < max_attempts;

ANALYZE outbox_events;

