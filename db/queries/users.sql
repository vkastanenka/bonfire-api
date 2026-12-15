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

-- name: UserEmailExists :one
SELECT
    EXISTS (
        SELECT
            1
        FROM
            users
        WHERE
            email = @email::citext);

-- name: UserPasswordCreate :exec
INSERT INTO user_passwords(user_id, password_hash, updated_at)
    VALUES (@user_id::uuid, @password_hash::text, @updated_at::timestamptz);

-- name: UserPasswordGet :one
SELECT
    user_passwords.*
FROM
    user_passwords
WHERE
    user_id = @user_id::uuid;

-- name: UserPasswordUpdate :execrows
UPDATE
    user_passwords
SET
    password_hash = @password_hash::text,
    updated_at = @updated_at::timestamptz
WHERE
    user_id = @user_id::uuid;

-- name: UserPasswordDelete :execrows
DELETE FROM user_passwords
WHERE user_id = @user_id::uuid;

-- name: UserPasswordResetRequestUpsert :exec
INSERT INTO user_password_reset_requests(user_id, token_hash, expires_at)
    VALUES (@user_id::uuid, @token_hash::bytea, @expires_at::timestamptz)
ON CONFLICT (user_id)
    DO UPDATE SET
        token_hash = EXCLUDED.token_hash,
        expires_at = EXCLUDED.expires_at;

-- name: UserPasswordResetRequestConsume :one
-- Consumes the token, sets the new password and drops any pending email change, in one atomic statement.
WITH consumed AS (
    DELETE FROM user_password_reset_requests
    WHERE token_hash = @token_hash::bytea
        AND expires_at > @now::timestamptz
    RETURNING
        user_id
),
revoked_email_request AS (
    DELETE FROM user_email_update_requests
    WHERE user_id IN (
            SELECT
                user_id
            FROM
                consumed))
UPDATE
    user_passwords
SET
    password_hash = @password_hash::text,
    updated_at = @now::timestamptz
FROM
    consumed
WHERE
    user_passwords.user_id = consumed.user_id
RETURNING
    user_passwords.user_id;

-- name: UserPasswordResetRequestDeleteExpired :execrows
DELETE FROM user_password_reset_requests
WHERE expires_at <= @now::timestamptz;

-- name: UserEmailUpdateRequestUpsert :exec
INSERT INTO user_email_update_requests(user_id, new_email, token_hash, expires_at)
    VALUES (@user_id::uuid, @new_email::citext, @token_hash::bytea, @expires_at::timestamptz)
ON CONFLICT (user_id)
    DO UPDATE SET
        new_email = EXCLUDED.new_email,
        token_hash = EXCLUDED.token_hash,
        expires_at = EXCLUDED.expires_at;

-- name: UserEmailUpdateRequestConfirm :one
WITH consumed AS (
    DELETE FROM user_email_update_requests
    WHERE token_hash = @token_hash::bytea
        AND expires_at > @now::timestamptz
    RETURNING
        user_id,
        new_email
),
revoked_reset AS (
    DELETE FROM user_password_reset_requests
    WHERE user_id IN (
            SELECT
                user_id
            FROM
                consumed))
UPDATE
    users
SET
    email = consumed.new_email,
    email_verified_at = @now::timestamptz,
    updated_at = @now::timestamptz
FROM
    consumed
WHERE
    users.id = consumed.user_id
    AND users.disabled_at IS NULL
    AND users.deleted_at IS NULL
RETURNING
    users.*;

-- name: UserEmailUpdateRequestDeleteExpired :execrows
DELETE FROM user_email_update_requests
WHERE expires_at <= @now::timestamptz;

-- name: UserPendingRequestsRevoke :exec
WITH email_requests AS (
    DELETE FROM user_email_update_requests
    WHERE user_id = @user_id::uuid)
DELETE FROM user_password_reset_requests
WHERE user_id = @user_id::uuid;

