package bootstrap

import (
	"context"

	"bonfire-api/internal/channel"
	"bonfire-api/internal/relation"
	"bonfire-api/internal/user"

	"github.com/google/uuid"
)

type Service struct {
	gatewayCache      gatewayCache
	channelMemberRepo channelMemberRepository
	relationRepo      relationRepository
	userRepo          userRepository
	userBlockRepo     userBlockRepository
}

func NewService(
	gatewayCache gatewayCache,
	channelMemberRepo channelMemberRepository,
	relationRepo relationRepository,
	userRepo userRepository,
	userBlockRepo userBlockRepository,
) *Service {
	return &Service{
		gatewayCache:      gatewayCache,
		channelMemberRepo: channelMemberRepo,
		relationRepo:      relationRepo,
		userRepo:          userRepo,
		userBlockRepo:     userBlockRepo,
	}
}

type Result struct {
	User      *user.User
	Relations []*relation.Relation
	Channels  []*channel.Membership
	Peers     []*user.Peer
	BlockIDs  []uuid.UUID
}

func (s *Service) Bootstrap(ctx context.Context, userID uuid.UUID) (*Result, error) {
	// Get user
	u, err := s.userRepo.Get(ctx, userID)
	if err != nil {
		return nil, err
	}

	// Get user relations
	relations, err := s.relationRepo.ListByUserID(ctx, userID, relation.MaxRelations)
	if err != nil {
		return nil, err
	}

	// Get user outgoing blocks
	blockIDs, err := s.userBlockRepo.ListOutgoingUserIDs(ctx, userID)
	if err != nil {
		return nil, err
	}

	// Get channel memberships
	channels, err := s.channelMemberRepo.ListVisibleByUserID(ctx, userID, channel.MaxMemberships)
	if err != nil {
		return nil, err
	}

	// Get user and presence ids
	userIDs := make(idSet)
	presenceIDs := make(idSet)

	userIDs.add(blockIDs...)

	for _, r := range relations {
		peerID := r.PeerID(userID)
		userIDs.add(peerID)
		if r.Type == relation.TypeFriend {
			presenceIDs.add(peerID)
		}
	}

	for _, c := range channels {
		userIDs.add(c.PeerIDs...)
		presenceIDs.add(c.PeerIDs...)
	}

	// Get all users
	users, err := s.userRepo.ListPublicByIDs(ctx, userIDs.slice())
	if err != nil {
		return nil, err
	}

	// Get peer presences
	presences, err := s.gatewayCache.GetPresenceByUserIDs(ctx, presenceIDs.slice())
	if err != nil {
		return nil, err
	}

	// Create peers
	peers := make([]*user.Peer, 0, len(users))
	for _, pu := range users {
		p := &user.Peer{User: pu}
		if pr, ok := presences[pu.ID]; ok {
			p.Presence = pr
		}
		peers = append(peers, p)
	}

	return &Result{
		User:      u,
		Relations: relations,
		Channels:  channels,
		Peers:     peers,
		BlockIDs:  blockIDs,
	}, nil
}

type idSet map[uuid.UUID]struct{}

func (s idSet) add(ids ...uuid.UUID) {
	for _, id := range ids {
		s[id] = struct{}{}
	}
}

func (s idSet) slice() []uuid.UUID {
	out := make([]uuid.UUID, 0, len(s))
	for id := range s {
		out = append(out, id)
	}
	return out
}
