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
        new_email)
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

-- name: UserEmailUpdateRequestDelete :exec
DELETE FROM user_email_update_requests
WHERE user_id = @user_id::uuid;

-- name: UserEmailUpdateRequestDeleteExpired :execrows
DELETE FROM user_email_update_requests
WHERE expires_at <= @now::timestamptz;

