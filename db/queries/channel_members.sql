-- name: ChannelMemberCreateBatch :copyfrom
INSERT INTO channel_members(channel_id, user_id, last_read_message_id, created_at, updated_at, muted_until, pinned_at, unread_count, is_visible)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: ChannelMemberGet :one
SELECT
    channel_members.*
FROM
    channel_members
WHERE
    channel_id = @channel_id::uuid
    AND user_id = @user_id::uuid;

-- name: ChannelMemberListVisibleByUserID :many
SELECT
    sqlc.embed(cm),
    sqlc.embed(c),
    COALESCE((
        SELECT
            array_agg(p.user_id ORDER BY p.user_id)
        FROM channel_members p
        WHERE
            p.channel_id = cm.channel_id
            AND p.user_id <> cm.user_id), '{}')::uuid[] AS peer_ids
FROM
    channel_members cm
    JOIN channels c ON c.id = cm.channel_id
WHERE
    cm.user_id = @user_id::uuid
    AND cm.is_visible
ORDER BY
    cm.pinned_at DESC NULLS LAST,
    COALESCE(c.last_message_id, c.id) DESC,
    cm.channel_id DESC
LIMIT @limit_val::int;

-- name: ChannelMemberUpdateIsVisible :one
UPDATE
    channel_members
SET
    is_visible = @is_visible::boolean,
    updated_at = CASE WHEN is_visible = @is_visible::boolean THEN
        updated_at
    ELSE
        @updated_at::timestamptz
    END
WHERE
    channel_id = @channel_id::uuid
    AND user_id = @user_id::uuid
RETURNING
    channel_members.*;

-- name: ChannelMemberUpdateLastReadMessage :one
UPDATE
    channel_members cm
SET
    last_read_message_id = GREATEST(cm.last_read_message_id, @message_id::uuid),
    unread_count = CASE WHEN @message_id::uuid >= c.last_message_id THEN
        0
    ELSE
        cm.unread_count
    END,
    updated_at = CASE WHEN cm.last_read_message_id IS NULL
        OR @message_id::uuid > cm.last_read_message_id
        OR (@message_id::uuid >= c.last_message_id
            AND cm.unread_count > 0) THEN
        @updated_at::timestamptz
    ELSE
        cm.updated_at
    END
FROM
    channels c
WHERE
    c.id = cm.channel_id
    AND cm.channel_id = @channel_id::uuid
    AND cm.user_id = @user_id::uuid
    AND EXISTS (
        SELECT
            1
        FROM
            messages m
        WHERE
            m.id = @message_id::uuid
            AND m.channel_id = cm.channel_id)
RETURNING
    cm.*;

-- name: ChannelMemberUpdateMutedUntil :one
UPDATE
    channel_members
SET
    muted_until = sqlc.narg('muted_until')::timestamptz,
    updated_at = CASE WHEN muted_until IS NOT DISTINCT FROM sqlc.narg('muted_until')::timestamptz THEN
        updated_at
    ELSE
        @updated_at::timestamptz
    END
WHERE
    channel_id = @channel_id::uuid
    AND user_id = @user_id::uuid
RETURNING
    channel_members.*;

-- name: ChannelMemberUpdatePinnedAt :one
UPDATE
    channel_members
SET
    pinned_at = CASE WHEN sqlc.narg('pinned_at')::timestamptz IS NULL THEN
        NULL
    ELSE
        COALESCE(pinned_at, sqlc.narg('pinned_at')::timestamptz)
    END,
    updated_at = CASE WHEN (pinned_at IS NULL) =(sqlc.narg('pinned_at')::timestamptz IS NULL) THEN
        updated_at
    ELSE
        @updated_at::timestamptz
    END
WHERE
    channel_id = @channel_id::uuid
    AND user_id = @user_id::uuid
RETURNING
    channel_members.*;

-- name: ChannelMemberIncrementPeersUnreadCount :many
UPDATE
    channel_members
SET
    unread_count = unread_count + @increment_amount::integer,
    is_visible = TRUE,
    updated_at = @updated_at::timestamptz
WHERE
    channel_id = @channel_id::uuid
    AND user_id != @user_id::uuid
    AND (muted_until IS NULL
        OR muted_until < @updated_at::timestamptz)
RETURNING
    channel_members.*;

