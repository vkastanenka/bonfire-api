CREATE EXTENSION IF NOT EXISTS citext;

CREATE TABLE outbox_events(
    id uuid PRIMARY KEY,
    locked_by uuid,
    created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    next_attempt_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    lease_expires_at timestamptz,
    processed_at timestamptz,
    attempts integer NOT NULL DEFAULT 0 CONSTRAINT attempts_non_negative CHECK (attempts >= 0),
    max_attempts integer NOT NULL DEFAULT 5 CONSTRAINT max_attempts_positive CHECK (max_attempts > 0),
    type text NOT NULL CONSTRAINT type_length CHECK (char_length(trim(type)) BETWEEN 1 AND 100),
    last_error text CONSTRAINT last_error_length CHECK (last_error IS NULL OR char_length(trim(last_error)) BETWEEN 1 AND 4096),
    payload jsonb NOT NULL CONSTRAINT payload_populated CHECK (payload != '{}'::jsonb AND payload != '[]'::jsonb),
    CONSTRAINT payload_size_limit CHECK (octet_length(payload::text) < 102400),
    CONSTRAINT attempts_limit CHECK (attempts <= max_attempts)
);

CREATE INDEX idx_outbox_events_claim ON outbox_events(next_attempt_at, lease_expires_at NULLS FIRST, id)
WHERE
    processed_at IS NULL AND attempts < max_attempts;

CREATE INDEX idx_outbox_events_cleanup ON outbox_events(processed_at, id)
WHERE
    processed_at IS NOT NULL;

CREATE TABLE users(
    id uuid PRIMARY KEY,
    created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    verified_at timestamptz,
    disabled_at timestamptz,
    delete_scheduled_at timestamptz,
    preferred_presence_until timestamptz,
    preferred_presence smallint CONSTRAINT preferred_presence_valid CHECK (preferred_presence IN (3, 4, 5)),
    email citext NOT NULL CONSTRAINT users_email_key UNIQUE CONSTRAINT email_length CHECK (char_length(email) BETWEEN 3 AND 255),
    username citext NOT NULL CONSTRAINT users_username_key UNIQUE CONSTRAINT username_length CHECK (char_length(username) BETWEEN 3 AND 32) CONSTRAINT username_valid CHECK (username NOT IN ('admin', 'root', 'support', 'system', 'moderator', 'bonfire')),
    display_name citext NOT NULL CONSTRAINT display_name_length CHECK (char_length(display_name) BETWEEN 1 AND 32),
    password_hash text NOT NULL CONSTRAINT password_hash_length CHECK (char_length(password_hash) BETWEEN 50 AND 255),
    phone text CONSTRAINT phone_valid CHECK (phone ~ '^\+[1-9]\d{1,14}$'),
    bio text CONSTRAINT bio_length CHECK (char_length(bio) <= 190),
    avatar_url text CONSTRAINT avatar_url_length CHECK (char_length(avatar_url) <= 2048),
    banner_color text CONSTRAINT banner_color_valid CHECK (banner_color ~* '^#[0-9a-f]{6}$')
);

CREATE INDEX idx_users_delete_scheduled_at ON users(delete_scheduled_at)
WHERE
    delete_scheduled_at IS NOT NULL;

CREATE UNIQUE INDEX idx_users_phone_unique ON users(phone)
WHERE
    phone IS NOT NULL;

CREATE TABLE sessions(
    id uuid PRIMARY KEY,
    user_id uuid NOT NULL CONSTRAINT fk_sessions_user REFERENCES users(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_seen_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    client_ip inet NOT NULL,
    refresh_token_hash bytea NOT NULL UNIQUE CONSTRAINT refresh_token_hash_length CHECK (octet_length(refresh_token_hash) = 32),
    os text NOT NULL DEFAULT 'UNKNOWN' CONSTRAINT os_length CHECK (char_length(os) BETWEEN 1 AND 100),
    client text NOT NULL DEFAULT 'UNKNOWN' CONSTRAINT client_length CHECK (char_length(client) BETWEEN 1 AND 100),
    user_agent text NOT NULL CONSTRAINT user_agent_length CHECK (char_length(user_agent) BETWEEN 1 AND 1000)
);

CREATE INDEX idx_sessions_expires_at ON sessions(expires_at);

CREATE INDEX idx_sessions_revoked_at ON sessions(revoked_at)
WHERE
    revoked_at IS NOT NULL;

CREATE INDEX idx_sessions_user_active ON sessions(user_id, expires_at, last_seen_at DESC)
WHERE
    revoked_at IS NULL;

CREATE TABLE channels(
    id uuid PRIMARY KEY,
    last_message_id uuid,
    updated_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE channel_members(
    channel_id uuid NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    last_read_message_id uuid,
    created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    muted_until timestamptz,
    pinned_at timestamptz,
    mention_count int NOT NULL DEFAULT 0 CHECK (mention_count >= 0),
    is_visible boolean NOT NULL DEFAULT TRUE,
    PRIMARY KEY (channel_id, user_id)
);

CREATE INDEX idx_channel_members_user_visible ON channel_members(user_id)
WHERE
    is_visible;

CREATE TABLE messages(
    id uuid PRIMARY KEY,
    channel_id uuid NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
    author_id uuid NOT NULL REFERENCES users(id),
    nonce uuid NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    edited_at timestamptz,
    content text CHECK (content ~ '\S' AND char_length(content) <= 4000),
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

CREATE TABLE direct_channels(
    user1_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    user2_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    channel_id uuid NOT NULL UNIQUE REFERENCES channels(id) ON DELETE CASCADE,
    PRIMARY KEY (user1_id, user2_id),
    CHECK (user1_id < user2_id)
);

CREATE INDEX idx_direct_channels_user2 ON direct_channels(user2_id);

