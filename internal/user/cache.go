package user

import (
	"bonfire-api/internal/redisx"
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const (
	PublicCacheTTL  = 24 * time.Hour
	PrivateCacheTTL = 24 * time.Hour
)

func PublicCacheKey(id uuid.UUID) string  { return "user:{" + id.String() + "}:public:v1" }
func PrivateCacheKey(id uuid.UUID) string { return "user:{" + id.String() + "}:private:v1" }

type Cache struct {
	client redis.Cmdable
}

func NewCache(client redis.Cmdable) *Cache {
	return &Cache{client: client}
}

func (c *Cache) Remove(ctx context.Context, id uuid.UUID) error {
	return redisx.Remove(ctx, c.client, redisx.ResourceUser, PublicCacheKey(id), PrivateCacheKey(id))
}
