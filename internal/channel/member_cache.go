package channel

import (
	"bonfire-api/internal/redisx"
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// UserVisibleMembershipsTTL is the base TTL; the helper adds jitter on top.
const UserVisibleMembershipsTTL = 45 * time.Minute

// UserVisibleMembershipsKey is a hash of channelID -> Member for visible memberships only,
// plus the loaded sentinel. A miss on a loaded hash means hidden or non-member.
// The {userID} hash tag keeps all of a user's keys in one cluster slot.
func UserVisibleMembershipsKey(id uuid.UUID) string {
	return "user:{" + id.String() + "}:visible_memberships"
}

// MemberCache is the Redis cache for channel memberships.
type MemberCache struct {
	client redis.Cmdable
}

func NewMemberCache(client redis.Cmdable) *MemberCache {
	return &MemberCache{client: client}
}

// GetVisibleByUserID returns a user's cached visible memberships.
// loaded=false means cold: load from the DB, then call SetVisibleByUserID.
func (c *MemberCache) GetVisibleByUserID(
	ctx context.Context,
	userID uuid.UUID,
) (map[uuid.UUID]*Member, bool, error) {
	return redisx.GetLoadedHash(
		ctx,
		c.client,
		redisx.ResourceMember,
		UserVisibleMembershipsKey(userID),
		UnmarshalMember,
	)
}

// SetVisibleByUserID replaces a user's cached visible memberships; an empty map is valid.
// Returns a too-large error past the safety cap; callers should log it and serve from the DB.
func (c *MemberCache) SetVisibleByUserID(
	ctx context.Context,
	userID uuid.UUID,
	members map[uuid.UUID]*Member,
) error {
	return redisx.ReplaceLoadedHash(
		ctx,
		c.client,
		redisx.ResourceMember,
		UserVisibleMembershipsKey(userID),
		members,
		UserVisibleMembershipsTTL,
		MarshalMember,
	)
}

// RemoveVisibleByUserID invalidates a user's cached visible memberships.
func (c *MemberCache) RemoveVisibleByUserID(ctx context.Context, userID uuid.UUID) error {
	return redisx.Remove(ctx, c.client, redisx.ResourceMember, UserVisibleMembershipsKey(userID))
}
