-- name: RelationCreatePending :one
INSERT INTO relations(user1_id, user2_id, actor_id, since, type)
    VALUES (LEAST(@user1_id::uuid, @user2_id::uuid), GREATEST(@user1_id::uuid, @user2_id::uuid), @actor_id::uuid, @since::timestamptz, 1)
ON CONFLICT (user1_id, user2_id)
    DO NOTHING
RETURNING
    relations.*;

-- name: RelationAccept :one
UPDATE
    relations
SET
    type = 2,
    since = @since::timestamptz
WHERE
    user1_id = LEAST(@user1_id::uuid, @user2_id::uuid)
    AND user2_id = GREATEST(@user1_id::uuid, @user2_id::uuid)
    AND type = 1
    AND actor_id <> @acceptor_id::uuid
RETURNING
    relations.*;

-- name: RelationGet :one
SELECT
    relations.*
FROM
    relations
WHERE
    user1_id = LEAST(@user1_id::uuid, @user2_id::uuid)
    AND user2_id = GREATEST(@user1_id::uuid, @user2_id::uuid);

-- name: RelationGetForUpdate :one
SELECT
    relations.*
FROM
    relations
WHERE
    user1_id = LEAST(@user1_id::uuid, @user2_id::uuid)
    AND user2_id = GREATEST(@user1_id::uuid, @user2_id::uuid)
FOR UPDATE;

-- name: RelationListByUserID :many
SELECT
    relations.*
FROM
    relations
WHERE
    user1_id = @user_id::uuid
    OR user2_id = @user_id::uuid
ORDER BY
    since DESC,
    user1_id DESC,
    user2_id DESC
LIMIT @limit_val::int;

-- name: RelationListTypeByUserID :many
SELECT
    relations.*,
    CASE WHEN user1_id = @user_id::uuid THEN
        user2_id
    ELSE
        user1_id
    END AS other_user_id
FROM
    relations
WHERE (user1_id = @user_id::uuid
    OR user2_id = @user_id::uuid)
AND type = @type::smallint
ORDER BY
    since DESC,
    user1_id DESC,
    user2_id DESC
LIMIT @limit_val::int;

-- name: RelationCountsByUserID :one
SELECT
    COUNT(*) AS total,
    COUNT(*) FILTER (WHERE actor_id <> @user_id::uuid) AS incoming,
    COUNT(*) FILTER (WHERE actor_id = @user_id::uuid) AS outgoing
FROM
    relations
WHERE (user1_id = @user_id::uuid
    OR user2_id = @user_id::uuid)
AND type = @type::smallint;

-- name: RelationDelete :execrows
DELETE FROM relations
WHERE user1_id = LEAST(@user1_id::uuid, @user2_id::uuid)
    AND user2_id = GREATEST(@user1_id::uuid, @user2_id::uuid);

-- name: RelationDeleteAllByUserID :execrows
DELETE FROM relations
WHERE user1_id = @user_id::uuid
    OR user2_id = @user_id::uuid;

