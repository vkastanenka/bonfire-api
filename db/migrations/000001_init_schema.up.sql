CREATE EXTENSION IF NOT EXISTS citext;

CREATE TABLE users(
    id uuid PRIMARY KEY,
    updated_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    email_verified_at timestamptz,
    disabled_at timestamptz,
    delete_scheduled_at timestamptz,
    deleted_at timestamptz,
    preferred_presence_until timestamptz,
    preferred_presence smallint CHECK (preferred_presence IN (3, 4, 5)),
    email citext NOT NULL UNIQUE CHECK (email ~ '^[^@\s]+@[^@\s]+$' AND char_length(email) <= 255),
    username citext NOT NULL UNIQUE CHECK (username ~ '^[a-zA-Z0-9]+$' AND char_length(username) BETWEEN 3 AND 32) CONSTRAINT users_username_reserved_check CHECK (username NOT IN ('admin', 'root', 'support', 'system', 'moderator', 'bonfire')),
    display_name text NOT NULL CHECK (display_name ~ '\S' AND char_length(display_name) <= 32),
    bio text CHECK (bio ~ '\S' AND char_length(bio) <= 190),
    banner_color text CHECK (banner_color ~* '^#[0-9a-f]{6}$'),
    CHECK (preferred_presence_until IS NULL OR preferred_presence IS NOT NULL),
    CHECK (deleted_at IS NULL OR delete_scheduled_at IS NULL)
);

CREATE INDEX idx_users_delete_scheduled_at ON users(delete_scheduled_at)
WHERE
    delete_scheduled_at IS NOT NULL;

CREATE VIEW user_public AS
SELECT
    id,
    updated_at,
    disabled_at,
    username,
    display_name,
    bio,
    banner_color
FROM
    users;

CREATE TABLE user_passwords(
    user_id uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    password_hash text NOT NULL CHECK (char_length(password_hash) BETWEEN 50 AND 255),
    updated_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE user_password_reset_requests(
    user_id uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    token_hash bytea NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    expires_at timestamptz NOT NULL
);

CREATE TABLE user_email_update_requests(
    user_id uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    new_email citext NOT NULL CHECK (new_email ~ '^[^@\s]+@[^@\s]+$' AND char_length(new_email) <= 255),
    token_hash bytea NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    expires_at timestamptz NOT NULL
);

CREATE TABLE outbox_events(
    id uuid PRIMARY KEY,
    locked_by uuid,
    created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    next_attempt_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    lease_expires_at timestamptz,
    processed_at timestamptz,
    dead_lettered_at timestamptz,
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts integer NOT NULL CHECK (max_attempts > 0),
    type text NOT NULL CHECK (type ~ '\S' AND char_length(type) <= 100),
    last_error text CHECK (last_error ~ '\S' AND char_length(last_error) <= 4096),
    trace_id text CHECK (trace_id ~ '\S' AND char_length(trace_id) <= 128),
    payload jsonb NOT NULL CHECK (payload NOT IN ('{}'::jsonb, '[]'::jsonb) AND octet_length(payload::text) < 102400),
    CHECK (attempts <= max_attempts),
    CHECK ((locked_by IS NULL) =(lease_expires_at IS NULL)),
    CHECK (processed_at IS NULL OR dead_lettered_at IS NULL),
    CHECK (locked_by IS NULL OR next_attempt_at = lease_expires_at)
)
WITH (
    autovacuum_vacuum_scale_factor = 0.01,
    autovacuum_vacuum_threshold = 1000,
    autovacuum_analyze_scale_factor = 0.02
);

CREATE INDEX idx_outbox_events_claim ON outbox_events(next_attempt_at, id)
WHERE
    processed_at IS NULL AND dead_lettered_at IS NULL AND attempts < max_attempts;

CREATE INDEX idx_outbox_events_exhausted ON outbox_events(next_attempt_at)
WHERE
    processed_at IS NULL AND dead_lettered_at IS NULL AND attempts >= max_attempts;

CREATE INDEX idx_outbox_events_dead ON outbox_events(dead_lettered_at, id)
WHERE
    dead_lettered_at IS NOT NULL;

CREATE INDEX idx_outbox_events_cleanup ON outbox_events(processed_at, id)
WHERE
    processed_at IS NOT NULL;

CREATE TABLE sessions(
    id uuid PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    updated_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_seen_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    client_ip inet NOT NULL,
    refresh_token_hash bytea NOT NULL UNIQUE CHECK (octet_length(refresh_token_hash) = 32),
    os text NOT NULL DEFAULT 'UNKNOWN' CHECK (char_length(os) BETWEEN 1 AND 100),
    client text NOT NULL DEFAULT 'UNKNOWN' CHECK (char_length(client) BETWEEN 1 AND 100),
    user_agent text NOT NULL DEFAULT 'UNKNOWN' CHECK (char_length(user_agent) BETWEEN 1 AND 1000)
);

CREATE INDEX idx_sessions_user_active ON sessions(user_id)
WHERE
    revoked_at IS NULL;

CREATE INDEX idx_sessions_expires_at ON sessions(expires_at);

CREATE INDEX idx_sessions_revoked_at ON sessions(revoked_at)
WHERE
    revoked_at IS NOT NULL;

CREATE TABLE channels(
    id uuid PRIMARY KEY,
    last_message_id uuid,
    updated_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE direct_channels(
    user1_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    user2_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    channel_id uuid NOT NULL UNIQUE REFERENCES channels(id) ON DELETE CASCADE,
    PRIMARY KEY (user1_id, user2_id),
    CHECK (user1_id < user2_id)
);

CREATE INDEX idx_direct_channels_user2 ON direct_channels(user2_id);

CREATE TABLE channel_members(
    channel_id uuid NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    last_read_message_id uuid,
    created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    muted_until timestamptz,
    pinned_at timestamptz,
    unread_count int NOT NULL DEFAULT 0 CHECK (unread_count >= 0),
    is_visible boolean NOT NULL DEFAULT TRUE,
    PRIMARY KEY (channel_id, user_id)
);

CREATE INDEX idx_channel_members_user_id ON channel_members(user_id);

CREATE TABLE messages(
    id uuid PRIMARY KEY,
    channel_id uuid NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
    author_id uuid NOT NULL REFERENCES users(id),
    nonce uuid NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    edited_at timestamptz,
    content text NOT NULL CHECK (content ~ '\S' AND char_length(content) <= 4000),
    UNIQUE (author_id, channel_id, nonce)
);

CREATE INDEX idx_messages_channel_id ON messages(channel_id, id DESC);

CREATE TABLE relations(
    user1_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    user2_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    actor_id uuid NOT NULL,
    since timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    type smallint NOT NULL CONSTRAINT type_valid CHECK (type IN (1, 2)),
    PRIMARY KEY (user1_id, user2_id),
    CHECK (user1_id < user2_id),
    CHECK (actor_id IN (user1_id, user2_id))
);

CREATE INDEX idx_relations_user2 ON relations(user2_id);

CREATE TABLE user_blocks(
    blocker_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    blocked_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (blocker_id, blocked_id),
    CHECK (blocker_id <> blocked_id)
);

CREATE INDEX idx_user_blocks_blocked ON user_blocks(blocked_id);

