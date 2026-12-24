-- name: DirectChannelCreate :one
INSERT INTO direct_channels(user1_id, user2_id, channel_id)
    VALUES (LEAST(@user1_id::uuid, @user2_id::uuid), GREATEST(@user1_id::uuid, @user2_id::uuid), @channel_id::uuid)
RETURNING
    direct_channels.*;

-- name: DirectChannelGetByUserIDs :one
SELECT
    direct_channels.*
FROM
    direct_channels
WHERE
    user1_id = LEAST(@user1_id::uuid, @user2_id::uuid)
    AND user2_id = GREATEST(@user1_id::uuid, @user2_id::uuid);

