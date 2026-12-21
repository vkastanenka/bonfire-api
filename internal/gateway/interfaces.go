package gateway

import (
	"bonfire-api/internal/redisx"
	"context"

	"github.com/google/uuid"
)

type pubSub interface {
	Publish(ctx context.Context, messages map[string][]byte) error
	Subscribe(ctx context.Context, channel string) (*redisx.Subscription, error)
}

type relationCache interface {
	GetFriendChannels(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, map[uuid.UUID]uuid.UUID, error)
}
