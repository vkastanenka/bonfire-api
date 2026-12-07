package bootstrap

import (
	"bytes"
	"context"
	"slices"
	"time"

	"bonfire-api/internal/channel"

	"github.com/google/uuid"
)

type Service struct {
	cache        *Cache
	channelRepo  ChannelRepository
	memberRepo   ChannelMemberRepository
	relationRepo RelationRepository
	userRepo     UserRepository
}

func NewService(
	cache *Cache,
	channelRepo ChannelRepository,
	memberRepo ChannelMemberRepository,
	relationRepo RelationRepository,
	userRepo UserRepository,
) *Service {
	return &Service{
		cache:        cache,
		channelRepo:  channelRepo,
		memberRepo:   memberRepo,
		relationRepo: relationRepo,
		userRepo:     userRepo,
	}
}

type Result struct {
	// User          *user.User                       // me
	// Relations map[uuid.UUID]Relationship       // key: peer user ID
	// Channels      map[uuid.UUID]ChannelView        // key: channel ID
	// ChannelMembers   map[uuid.UUID]*channel.Member    // key: channel ID (mine only)
	// PeerUsers         map[uuid.UUID]*user.User         // key: user ID
	// PeerPresences     map[uuid.UUID]gateway.Presence   // key: user ID
}

func (s *Service) Bootstrap(ctx context.Context, userID uuid.UUID) (*Result, error) {
	// Get user relations
	// > RelationListByUserID

	// Get user outgoing blocks
	// > UserBlockListOutgoing

	// Get user channel members
	// > ChannelMemberListVisibleByUserID

	// Get channel members channel ids

	// Get channels
	// > ChannelListByIDs

	// Get channel peer ids
	// > ChannelMemberListPeerIDsByChannelIDs

	// Get all users
	// > UserListByIDs

	// Get peer presences
	// > Gateway cache

	// Extract request user model from users slice

	// Create views / DTOs

	return nil, nil
}

func sortSidebar(channels []*channel.Channel, userMembersMap map[uuid.UUID]*channel.Member) {
	pinnedAt := func(c *channel.Channel) time.Time {
		if c == nil {
			return time.Time{}
		}
		if m := userMembersMap[c.ID]; m != nil && m.PinnedAt != nil {
			return *m.PinnedAt
		}
		return time.Time{}
	}

	slices.SortFunc(channels, func(a, b *channel.Channel) int {
		pinA, pinB := pinnedAt(a), pinnedAt(b)
		isPinnedA, isPinnedB := !pinA.IsZero(), !pinB.IsZero()

		if isPinnedA != isPinnedB {
			if isPinnedA {
				return -1
			}
			return 1
		}
		if isPinnedA && isPinnedB {
			if cmp := pinB.Compare(pinA); cmp != 0 {
				return cmp
			}
		}

		var tA, tB time.Time
		if a != nil {
			tA = a.LastMessageAt
		}
		if b != nil {
			tB = b.LastMessageAt
		}
		if cmp := tB.Compare(tA); cmp != 0 {
			return cmp
		}

		var cA, cB time.Time
		if a != nil {
			cA = a.CreatedAt
		}
		if b != nil {
			cB = b.CreatedAt
		}
		if cmp := cB.Compare(cA); cmp != 0 {
			return cmp
		}

		var idA, idB uuid.UUID
		if a != nil {
			idA = a.ID
		}
		if b != nil {
			idB = b.ID
		}
		return bytes.Compare(idA[:], idB[:])
	})
}
