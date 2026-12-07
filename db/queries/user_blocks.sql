-- name: UserBlockCreate :one
INSERT INTO user_blocks(blocker_id, blocked_id, created_at)
    VALUES (@blocker_id::uuid, @blocked_id::uuid, @created_at::timestamptz)
ON CONFLICT (blocker_id, blocked_id)
    DO UPDATE SET
        created_at = user_blocks.created_at
    RETURNING
        user_blocks.*;

-- name: UserBlockCreateAndRemoveRelation :one
WITH removed AS (
    DELETE FROM relations
    WHERE user1_id = LEAST(@blocker_id::uuid, @blocked_id::uuid)
        AND user2_id = GREATEST(@blocker_id::uuid, @blocked_id::uuid))
INSERT INTO user_blocks(blocker_id, blocked_id, created_at)
    VALUES (@blocker_id::uuid, @blocked_id::uuid, @created_at::timestamptz)
ON CONFLICT (blocker_id, blocked_id)
    DO UPDATE SET
        created_at = user_blocks.created_at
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

-- name: UserBlockListOutgoing :many
SELECT
    user_blocks.*
FROM
    user_blocks
WHERE
    blocker_id = @user_id::uuid
ORDER BY
    created_at DESC,
    blocked_id DESC
LIMIT @limit_val::int;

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

