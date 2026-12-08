-- name: UserCreate :one
INSERT INTO users(id, email, username, display_name, password_hash, bio, banner_color, preferred_presence, preferred_presence_until, verified_at, disabled_at, delete_scheduled_at, deleted_at, updated_at)
    VALUES (@id::uuid, @email::citext, @username::citext, @display_name::text, @password_hash::text, sqlc.narg('bio')::text, sqlc.narg('banner_color')::text, sqlc.narg('preferred_presence')::smallint, sqlc.narg('preferred_presence_until')::timestamptz, sqlc.narg('verified_at')::timestamptz, sqlc.narg('disabled_at')::timestamptz, sqlc.narg('delete_scheduled_at')::timestamptz, sqlc.narg('deleted_at')::timestamptz, @updated_at::timestamptz)
RETURNING
    users.*;

-- name: UserGetAuthByEmail :one
SELECT
    users.*
FROM
    users
WHERE
    email = @email::citext;

-- name: UserGetMe :one
SELECT
    id,
    updated_at,
    verified_at,
    disabled_at,
    delete_scheduled_at,
    deleted_at,
    preferred_presence,
    preferred_presence_until,
    email,
    username,
    display_name,
    bio,
    banner_color
FROM
    users
WHERE
    id = @id::uuid;

-- name: UserGetPublic :one
SELECT
    users_public.*
FROM
    users_public
WHERE
    id = @id::uuid;

-- name: UserGetPublicByUsername :one
SELECT
    users_public.*
FROM
    users_public
WHERE
    username = @username::citext;

-- name: UserListPublicByIDs :many
SELECT
    users_public.*
FROM
    users_public
WHERE
    id = ANY (@user_ids::uuid[]);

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

-- name: UserUpdate :one
UPDATE
    users
SET
    email = @email::citext,
    username = @username::citext,
    display_name = @display_name::text,
    password_hash = @password_hash::text,
    bio = sqlc.narg('bio')::text,
    banner_color = sqlc.narg('banner_color')::text,
    preferred_presence = sqlc.narg('preferred_presence')::smallint,
    preferred_presence_until = sqlc.narg('preferred_presence_until')::timestamptz,
    verified_at = sqlc.narg('verified_at')::timestamptz,
    disabled_at = sqlc.narg('disabled_at')::timestamptz,
    delete_scheduled_at = sqlc.narg('delete_scheduled_at')::timestamptz,
    deleted_at = sqlc.narg('deleted_at')::timestamptz,
    updated_at = @updated_at::timestamptz
WHERE
    id = @id::uuid
RETURNING
    users.*;

-- name: UserUpdateEmail :one
UPDATE
    users
SET
    email = @email::citext,
    updated_at = @updated_at::timestamptz
WHERE
    id = @id::uuid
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

-- name: UserUpdatePasswordHash :one
UPDATE
    users
SET
    password_hash = @password_hash::text,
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

-- name: UserUpdatePresence :one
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

-- name: UserVerify :one
UPDATE
    users
SET
    verified_at = @verified_at::timestamptz,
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

-- name: UserUpdateBatch :many
UPDATE
    users AS u
SET
    email = rows.email,
    username = rows.username,
    display_name = rows.display_name,
    password_hash = rows.password_hash,
    bio = rows.bio,
    banner_color = rows.banner_color,
    preferred_presence = rows.preferred_presence,
    preferred_presence_until = rows.preferred_presence_until,
    verified_at = rows.verified_at,
    disabled_at = rows.disabled_at,
    delete_scheduled_at = rows.delete_scheduled_at,
    deleted_at = rows.deleted_at,
    updated_at = rows.updated_at
FROM
    jsonb_to_recordset(@payload::jsonb) AS rows (id uuid,
        email citext,
        username citext,
        display_name text,
        password_hash text,
        bio text,
        banner_color text,
        preferred_presence smallint,
        preferred_presence_until timestamptz,
        verified_at timestamptz,
        disabled_at timestamptz,
        delete_scheduled_at timestamptz,
        deleted_at timestamptz,
        updated_at timestamptz)
WHERE
    u.id = rows.id
RETURNING
    u.*;

