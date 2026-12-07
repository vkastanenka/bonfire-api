package bootstrap

import (
	"bonfire-api/internal/channel"
	"bonfire-api/internal/gateway"
	"bonfire-api/internal/relation"
	"bonfire-api/internal/user"
	"context"

	"github.com/google/uuid"
)

type gatewayCache interface {
	GetPresenceByUserIDs(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]gateway.Presence, error)
}

type channelMemberRepository interface {
	ListVisibleByUserID(ctx context.Context, userID uuid.UUID, limit int) ([]*channel.Membership, error)
}

type relationRepository interface {
	ListByUserID(ctx context.Context, userID uuid.UUID, limit int) ([]*relation.Relation, error)
}

type userRepository interface {
	Get(ctx context.Context, id uuid.UUID) (*user.User, error)
	ListPublicByIDs(ctx context.Context, ids []uuid.UUID) ([]*user.User, error)
}

type userBlockRepository interface {
	ListOutgoingUserIDs(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error)
}
