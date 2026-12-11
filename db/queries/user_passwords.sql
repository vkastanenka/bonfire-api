-- name: UserPasswordCreate :exec
INSERT INTO user_passwords(user_id, password_hash, updated_at)
    VALUES (@user_id::uuid, @password_hash::text, @updated_at::timestamptz);

-- name: UserPasswordGet :one
SELECT
    user_id,
    password_hash,
    updated_at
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

