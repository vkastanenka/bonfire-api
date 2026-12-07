-- name: UserCreate :one
INSERT INTO users(id, email, username, display_name, password_hash, phone, bio, avatar_url, banner_color, preferred_presence, preferred_presence_until, verified_at, disabled_at, delete_scheduled_at, created_at, updated_at)
    VALUES (@id::uuid, @email::citext, @username::citext, @display_name::citext, @password_hash::text, sqlc.narg('phone')::text, sqlc.narg('bio')::text, sqlc.narg('avatar_url')::text, sqlc.narg('banner_color')::text, sqlc.narg('preferred_presence')::smallint, sqlc.narg('preferred_presence_until')::timestamptz, sqlc.narg('verified_at')::timestamptz, sqlc.narg('disabled_at')::timestamptz, sqlc.narg('delete_scheduled_at')::timestamptz, @created_at::timestamptz, @updated_at::timestamptz)
RETURNING
    users.*;

-- name: UserGet :one
SELECT
    users.*
FROM
    users
WHERE
    id = $1;

-- name: UserGetByEmail :one
SELECT
    users.*
FROM
    users
WHERE
    email = $1;

-- name: UserGetByUsername :one
SELECT
    users.*
FROM
    users
WHERE
    username = $1;

-- name: UserListPublicByIDs :many
SELECT
    id,
    updated_at,
    verified_at,
    disabled_at,
    delete_scheduled_at,
    deleted_at,
    preferred_presence_until,
    preferred_presence,
    username,
    display_name,
    bio,
    banner_color
FROM
    users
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

-- name: UserUpdate :one
UPDATE
    users
SET
    email = @email::citext,
    username = @username::citext,
    display_name = @display_name::citext,
    password_hash = @password_hash::text,
    phone = sqlc.narg('phone')::text,
    bio = sqlc.narg('bio')::text,
    avatar_url = sqlc.narg('avatar_url')::text,
    banner_color = sqlc.narg('banner_color')::text,
    preferred_presence = sqlc.narg('preferred_presence')::smallint,
    preferred_presence_until = sqlc.narg('preferred_presence_until')::timestamptz,
    verified_at = sqlc.narg('verified_at')::timestamptz,
    disabled_at = sqlc.narg('disabled_at')::timestamptz,
    delete_scheduled_at = sqlc.narg('delete_scheduled_at')::timestamptz,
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

-- name: UserUpdatePhone :one
UPDATE
    users
SET
    phone = sqlc.narg('phone')::text,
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
    display_name = @display_name::citext,
    bio = sqlc.narg('bio')::text,
    avatar_url = sqlc.narg('avatar_url')::text,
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
    phone = rows.phone,
    bio = rows.bio,
    avatar_url = rows.avatar_url,
    banner_color = rows.banner_color,
    preferred_presence = rows.preferred_presence,
    preferred_presence_until = rows.preferred_presence_until,
    verified_at = rows.verified_at,
    disabled_at = rows.disabled_at,
    delete_scheduled_at = rows.delete_scheduled_at,
    updated_at = rows.updated_at
FROM
    jsonb_to_recordset(@payload::jsonb) AS rows (id uuid,
        email citext,
        username citext,
        display_name citext,
        password_hash text,
        phone text,
        bio text,
        avatar_url text,
        banner_color text,
        preferred_presence smallint,
        preferred_presence_until timestamptz,
        verified_at timestamptz,
        disabled_at timestamptz,
        delete_scheduled_at timestamptz,
        updated_at timestamptz)
WHERE
    u.id = rows.id
RETURNING
    u.*;

