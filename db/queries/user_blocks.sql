-- name: UserBlockCreate :one
INSERT INTO user_blocks(blocker_id, blocked_id, created_at)
    VALUES (@blocker_id::uuid, @blocked_id::uuid, @created_at::timestamptz)
ON CONFLICT (blocker_id, blocked_id)
    DO NOTHING
RETURNING
    user_blocks.*;

-- name: UserBlockGet :one
SELECT
    user_blocks.*
FROM
    user_blocks
WHERE
    blocker_id = @blocker_id::uuid
    AND blocked_id = @blocked_id::uuid;

-- name: UserBlockExistsEitherDirection :one
SELECT
    EXISTS (
        SELECT
            1
        FROM
            user_blocks
        WHERE (blocker_id = @user1_id::uuid
            AND blocked_id = @user2_id::uuid)
        OR (blocker_id = @user2_id::uuid
            AND blocked_id = @user1_id::uuid));

-- name: UserBlockListOutgoingIDs :many
SELECT
    blocked_id
FROM
    user_blocks
WHERE
    blocker_id = @user_id::uuid
LIMIT @limit_val::int;

-- name: UserBlockListIncomingIDs :many
SELECT
    blocker_id
FROM
    user_blocks
WHERE
    blocked_id = @user_id::uuid
LIMIT @limit_val::int;

-- name: UserBlockListOutgoingIDsAmong :many
SELECT
    blocked_id
FROM
    user_blocks
WHERE
    blocker_id = @user_id::uuid
    AND blocked_id = ANY (@peer_ids::uuid[]);

-- name: UserBlockCountOutgoing :one
SELECT
    COUNT(*)
FROM
    user_blocks
WHERE
    blocker_id = @user_id::uuid;

-- name: UserBlockCountIncoming :one
SELECT
    COUNT(*)
FROM
    user_blocks
WHERE
    blocked_id = @user_id::uuid;

-- name: UserBlockDelete :execrows
DELETE FROM user_blocks
WHERE blocker_id = @blocker_id::uuid
    AND blocked_id = @blocked_id::uuid;

-- name: UserBlockDeleteAllByUserID :execrows
DELETE FROM user_blocks
WHERE blocker_id = @user_id::uuid
    OR blocked_id = @user_id::uuid;

