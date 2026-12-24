-- name: ChannelCreate :one
INSERT INTO channels(id, last_message_id, updated_at)
    VALUES (@id::uuid, sqlc.narg('last_message_id')::uuid, @updated_at::timestamptz)
RETURNING
    channels.*;

-- name: ChannelGet :one
SELECT
    channels.*
FROM
    channels
WHERE
    id = @id::uuid;

-- name: ChannelGetForShare :one
SELECT
    channels.*
FROM
    channels
WHERE
    id = @id::uuid FOR SHARE;

-- name: ChannelGetForNoKeyUpdate :one
SELECT
    channels.*
FROM
    channels
WHERE
    id = @id::uuid
FOR NO KEY UPDATE;

-- name: ChannelListByIDs :many
SELECT
    channels.*
FROM
    channels
WHERE
    id = ANY (@ids::uuid[]);

-- name: ChannelUpdateLastMessage :one
UPDATE
    channels
SET
    last_message_id = GREATEST(last_message_id, @last_message_id::uuid),
    updated_at = CASE WHEN last_message_id IS NULL
        OR @last_message_id::uuid > last_message_id THEN
        @updated_at::timestamptz
    ELSE
        updated_at
    END
WHERE
    id = @id::uuid
RETURNING
    channels.*;

-- name: ChannelRewindLastMessage :one
UPDATE
    channels c
SET
    last_message_id =(
        SELECT
            m.id
        FROM
            messages m
        WHERE
            m.channel_id = c.id
            AND m.id < @deleted_message_id::uuid
        ORDER BY
            m.id DESC
        LIMIT 1),
updated_at = @updated_at::timestamptz
WHERE
    c.id = @id::uuid
    AND c.last_message_id = @deleted_message_id::uuid
RETURNING
    c.*;

