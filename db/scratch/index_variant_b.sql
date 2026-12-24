DROP INDEX IF EXISTS idx_outbox_events_claim;

CREATE INDEX idx_outbox_events_claim ON outbox_events(next_attempt_at, id, type)
WHERE
    processed_at IS NULL AND dead_lettered_at IS NULL AND attempts < max_attempts;

ANALYZE outbox_events;

