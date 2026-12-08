package token

import (
	"context"
	"math"
	"time"

	"bonfire-api/internal/errs"
	"bonfire-api/internal/redis"

	redisdriver "github.com/redis/go-redis/v9"
)

type Cache struct {
	client redisdriver.Cmdable
}

func NewCache(client redisdriver.Cmdable) *Cache {
	return &Cache{client: client}
}

func (c *Cache) ConsumePasswordReset(ctx context.Context, claims *Claims) error {
	return c.consumeJTI(ctx, "forgot_password", claims)
}

func (c *Cache) ConsumeRefresh(ctx context.Context, claims *Claims) error {
	return c.consumeJTI(ctx, "refresh", claims)
}

func (c *Cache) ConsumeEmailVerify(ctx context.Context, claims *Claims) error {
	return c.consumeJTI(ctx, "email_verify", claims)
}

var tokenConsumeJTIScript = redisdriver.NewScript(`
	local key = KEYS[1]
	local ttl = tonumber(ARGV[1])

	if redis.call('EXISTS', key) == 1 then
		return 0
	end

	redis.call('SET', key, '1', 'EX', ttl)
	return 1
`)

func (c *Cache) consumeJTI(ctx context.Context, keyCategory string, claims *Claims) error {
	if claims == nil {
		return errs.Internal("Token claims cannot be nil.").
			Resource("type", keyCategory, "", "")
	}

	remainingTTL := time.Until(claims.ExpiresAt.Time) + DefaultClockLeeway
	if remainingTTL <= 0 {
		return ErrTokenConsumed().Meta("type", keyCategory)
	}

	ttlSeconds := int64(math.Ceil(remainingTTL.Seconds()))
	if ttlSeconds < 1 {
		ttlSeconds = 1
	}

	key := "token:consumed:" + keyCategory + ":{" + claims.ID + "}"

	res, err := tokenConsumeJTIScript.Run(
		ctx,
		c.client,
		[]string{key},
		ttlSeconds,
	).Int64()

	if err != nil {
		return redis.NewError(err, redis.ResourceToken)
	}

	if res == 0 {
		return ErrTokenConsumed().Meta("type", keyCategory)
	}

	return nil
}
