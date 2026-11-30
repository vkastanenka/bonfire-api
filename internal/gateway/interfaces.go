package gateway

import (
	"bonfire-api/internal/redis"
	"context"

	"github.com/google/uuid"
)

type pubSub interface {
	PublishBatch(ctx context.Context, messages map[string]any) error
	Subscribe(ctx context.Context, channels ...string) (*redis.Subscription, error)
}

type relationCache interface {
	GetFriendChannels(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, map[uuid.UUID]uuid.UUID, error)
}
