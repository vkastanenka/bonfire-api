-- name: UserCreate :one
INSERT INTO users(id, updated_at, email_verified_at, disabled_at, delete_scheduled_at, deleted_at, preferred_presence_until, preferred_presence, email, username, display_name, bio, banner_color)
    VALUES (@id::uuid, @updated_at::timestamptz, sqlc.narg('email_verified_at')::timestamptz, sqlc.narg('disabled_at')::timestamptz, sqlc.narg('delete_scheduled_at')::timestamptz, sqlc.narg('deleted_at')::timestamptz, sqlc.narg('preferred_presence_until')::timestamptz, sqlc.narg('preferred_presence')::smallint, @email::citext, @username::citext, @display_name::text, sqlc.narg('bio')::text, sqlc.narg('banner_color')::text)
RETURNING
    users.*;

-- name: UserGet :one
SELECT
    users.*
FROM
    users
WHERE
    id = @id::uuid;

-- name: UserGetPublic :one
SELECT
    user_public.*
FROM
    user_public
WHERE
    id = @id::uuid;

-- name: UserGetPublicByUsername :one
SELECT
    user_public.*
FROM
    user_public
WHERE
    username = @username::citext;

-- name: UserGetWithPasswordHash :one
SELECT
    sqlc.embed(users),
    p.password_hash
FROM
    users
    JOIN user_passwords p ON p.user_id = users.id
WHERE
    users.id = @id::uuid;

-- name: UserGetWithPasswordHashByEmail :one
SELECT
    sqlc.embed(users),
    p.password_hash
FROM
    users
    JOIN user_passwords p ON p.user_id = users.id
WHERE
    users.email = @email::citext;

-- name: UserListPublicByIDs :many
SELECT
    user_public.*
FROM
    user_public
WHERE
    id = ANY (@ids::uuid[]);

-- name: UserListDeleteScheduled :many
SELECT
    users.*
FROM
    users
WHERE
    delete_scheduled_at IS NOT NULL
    AND delete_scheduled_at <= @now::timestamptz
ORDER BY
    delete_scheduled_at ASC
LIMIT @limit_val::int
FOR UPDATE
    SKIP LOCKED;

-- name: UserUpdateEmail :one
UPDATE
    users
SET
    email = @email::citext,
    email_verified_at = @now::timestamptz,
    updated_at = @now::timestamptz
WHERE
    id = @id::uuid
    AND disabled_at IS NULL
    AND deleted_at IS NULL
RETURNING
    users.*;

-- name: UserUpdateUsername :one
UPDATE
    users
SET
    username = @username::citext,
    updated_at = @updated_at::timestamptz
WHERE
    id = @id::uuid
RETURNING
    users.*;

-- name: UserUpdateProfile :one
UPDATE
    users
SET
    display_name = @display_name::text,
    bio = sqlc.narg('bio')::text,
    banner_color = sqlc.narg('banner_color')::text,
    updated_at = @updated_at::timestamptz
WHERE
    id = @id::uuid
RETURNING
    users.*;

-- name: UserUpdatePreferredPresence :one
UPDATE
    users
SET
    preferred_presence = sqlc.narg('preferred_presence')::smallint,
    preferred_presence_until = sqlc.narg('preferred_presence_until')::timestamptz,
    updated_at = @updated_at::timestamptz
WHERE
    id = @id::uuid
RETURNING
    users.*;

-- name: UserVerifyEmail :one
UPDATE
    users
SET
    email_verified_at = @email_verified_at::timestamptz,
    updated_at = @updated_at::timestamptz
WHERE
    id = @id::uuid
RETURNING
    users.*;

-- name: UserSetDisabled :one
UPDATE
    users
SET
    disabled_at = sqlc.narg('disabled_at')::timestamptz,
    updated_at = @updated_at::timestamptz
WHERE
    id = @id::uuid
RETURNING
    users.*;

-- name: UserSetDeleteSchedule :one
UPDATE
    users
SET
    delete_scheduled_at = sqlc.narg('delete_scheduled_at')::timestamptz,
    disabled_at = sqlc.narg('disabled_at')::timestamptz,
    updated_at = @updated_at::timestamptz
WHERE
    id = @id::uuid
RETURNING
    users.*;

-- -- name: UserUpdateBatch :many
-- UPDATE
--     users AS u
-- SET
--     email = rows.email,
--     username = rows.username,
--     display_name = rows.display_name,
--     password_hash = rows.password_hash,
--     bio = rows.bio,
--     banner_color = rows.banner_color,
--     preferred_presence = rows.preferred_presence,
--     preferred_presence_until = rows.preferred_presence_until,
--     email_verified_at = rows.email_verified_at,
--     disabled_at = rows.disabled_at,
--     delete_scheduled_at = rows.delete_scheduled_at,
--     deleted_at = rows.deleted_at,
--     updated_at = rows.updated_at
-- FROM
--     jsonb_to_recordset(@payload::jsonb) AS rows (id uuid,
--         email citext,
--         username citext,
--         display_name text,
--         password_hash text,
--         bio text,
--         banner_color text,
--         preferred_presence smallint,
--         preferred_presence_until timestamptz,
--         email_verified_at timestamptz,
--         disabled_at timestamptz,
--         delete_scheduled_at timestamptz,
--         deleted_at timestamptz,
--         updated_at timestamptz)
-- WHERE
--     u.id = rows.id
-- RETURNING
--     u.*;
-- -- name: UserUpdate :one
-- UPDATE
--     users
-- SET
--     email = @email::citext,
--     username = @username::citext,
--     display_name = @display_name::text,
--     password_hash = @password_hash::text,
--     bio = sqlc.narg('bio')::text,
--     banner_color = sqlc.narg('banner_color')::text,
--     preferred_presence = sqlc.narg('preferred_presence')::smallint,
--     preferred_presence_until = sqlc.narg('preferred_presence_until')::timestamptz,
--     email_verified_at = sqlc.narg('email_verified_at')::timestamptz,
--     disabled_at = sqlc.narg('disabled_at')::timestamptz,
--     delete_scheduled_at = sqlc.narg('delete_scheduled_at')::timestamptz,
--     deleted_at = sqlc.narg('deleted_at')::timestamptz,
--     updated_at = @updated_at::timestamptz
-- WHERE
--     id = @id::uuid
-- RETURNING
--     users.*;
-- -- name: UserUpdatePasswordHash :one
-- UPDATE
--     users
-- SET
--     password_hash = @password_hash::text,
--     updated_at = @updated_at::timestamptz
-- WHERE
--     id = @id::uuid
-- RETURNING
--     users.*;
