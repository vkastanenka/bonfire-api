-- name: ChannelMemberCreateBatch :many
INSERT INTO channel_members(channel_id, user_id, last_read_message_id, last_read_message_at, pinned_at, muted_until, mention_count, is_visible, created_at, updated_at)
SELECT
    channel_id,
    user_id,
    last_read_message_id,
    last_read_message_at,
    pinned_at,
    muted_until,
    mention_count,
    is_visible,
    created_at,
    updated_at
FROM
    jsonb_to_recordset(@payload::jsonb) AS rows (channel_id uuid,
        user_id uuid,
        last_read_message_id uuid,
        last_read_message_at timestamptz,
        pinned_at timestamptz,
        muted_until timestamptz,
        mention_count int,
        is_visible boolean,
        created_at timestamptz,
        updated_at timestamptz)
ON CONFLICT (channel_id,
    user_id)
    DO UPDATE SET
        last_read_message_id = EXCLUDED.last_read_message_id,
        last_read_message_at = EXCLUDED.last_read_message_at,
        pinned_at = EXCLUDED.pinned_at,
        muted_until = EXCLUDED.muted_until,
        mention_count = EXCLUDED.mention_count,
        is_visible = EXCLUDED.is_visible,
        updated_at = EXCLUDED.updated_at
    RETURNING
        channel_members.*;

-- name: ChannelMemberGet :one
SELECT
    channel_members.*
FROM
    channel_members
WHERE
    channel_id = @channel_id::uuid
    AND user_id = @user_id::uuid;

-- name: ChannelMemberGetBatchByChannelIDs :many
SELECT
    channel_members.*
FROM
    channel_members
WHERE
    channel_id = ANY (@channel_ids::uuid[]);

-- name: ChannelMemberListVisibleByUserID :many
SELECT
    channel_members.*
FROM
    channel_members
WHERE
    user_id = @user_id::uuid
    AND is_visible = TRUE
ORDER BY
    pinned_at DESC NULLS LAST,
    channel_id DESC
LIMIT @limit_val::int;

-- name: ChannelMemberCountByChannelID :one
SELECT
    COUNT(*)::bigint
FROM
    channel_members
WHERE
    channel_id = @channel_id::uuid;

-- name: ChannelMemberCountByUserID :one
SELECT
    COUNT(*)::bigint
FROM
    channel_members
WHERE
    user_id = @user_id::uuid;

-- name: ChannelMemberCountBatchByUserID :many
SELECT
    user_id,
    COUNT(*)::bigint AS channel_count
FROM
    channel_members
WHERE
    user_id = ANY (@user_ids::uuid[])
GROUP BY
    user_id;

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
    channel_members
SET
    last_read_message_id = CASE WHEN last_read_message_id IS NULL
        OR @last_read_message_id::uuid >= last_read_message_id THEN
        @last_read_message_id::uuid
    ELSE
        last_read_message_id
    END,
    last_read_message_at = CASE WHEN last_read_message_id IS NULL
        OR @last_read_message_id::uuid >= last_read_message_id THEN
        @last_read_message_at::timestamptz
    ELSE
        last_read_message_at
    END,
    mention_count = CASE WHEN (last_read_message_id IS NULL
        OR @last_read_message_id::uuid >= last_read_message_id)
        AND @last_read_message_id::uuid IS NOT DISTINCT FROM (
            SELECT
                channels.last_message_id
            FROM
                channels
            WHERE
                channels.id = channel_members.channel_id) THEN
        0
    ELSE
        mention_count
    END,
    updated_at = CASE WHEN last_read_message_id IS NULL
        OR @last_read_message_id::uuid >= last_read_message_id THEN
        @updated_at::timestamptz
    ELSE
        updated_at
    END
WHERE
    channel_id = @channel_id::uuid
    AND user_id = @user_id::uuid
    AND EXISTS (
        SELECT
            1
        FROM
            messages
        WHERE
            messages.id = @last_read_message_id::uuid
            AND messages.channel_id = @channel_id::uuid)
RETURNING
    channel_members.*;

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

-- name: ChannelMemberIncrementPeersMentionCountByChannelID :many
UPDATE
    channel_members
SET
    mention_count = mention_count + @increment_amount::integer,
    is_visible = TRUE,
    updated_at = @updated_at::timestamptz
WHERE
    channel_id = @channel_id::uuid
    AND user_id != @user_id::uuid
    AND (muted_until IS NULL
        OR muted_until < @updated_at::timestamptz)
RETURNING
    channel_members.*;

-- name: ChannelMemberDelete :exec
DELETE FROM channel_members
WHERE channel_id = @channel_id::uuid
    AND user_id = @user_id::uuid;

