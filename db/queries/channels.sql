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

-- TODO: Confirm after implementations!
-- name: ChannelGetForShare :one
SELECT
    channels.*
FROM
    channels
WHERE
    id = @id::uuid FOR SHARE;

-- TODO: Confirm after implementations!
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
    last_message_id = sqlc.narg('last_message_id')::uuid,
    updated_at = @updated_at::timestamptz
WHERE
    id = @id::uuid
RETURNING
    channels.*;

