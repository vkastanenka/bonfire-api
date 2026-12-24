package bootstrap

import (
	"context"
	"log/slog"

	"bonfire-api/internal/channel"
	"bonfire-api/internal/gateway"
	"bonfire-api/internal/relation"
	"bonfire-api/internal/user"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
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
	Me             *user.Me
	Relations      []*relation.Relation
	Channels       []*channel.Membership
	Peers          []*user.Peer
	BlockedPeerIDs []uuid.UUID
}

func (s *Service) Bootstrap(ctx context.Context, userID uuid.UUID) (*Result, error) {
	var (
		me        *user.Me
		relations []*relation.Relation
		channels  []*channel.Membership
	)

	g, gctx := errgroup.WithContext(ctx)

	g.Go(func() (err error) {
		me, err = s.userRepo.GetMe(gctx, userID)
		return err
	})

	g.Go(func() (err error) {
		relations, err = s.relationRepo.ListByUserID(gctx, userID, relation.MaxRelations)
		return err
	})

	g.Go(func() (err error) {
		channels, err = s.channelMemberRepo.ListVisibleByUserID(gctx, userID, channel.MaxMemberships)
		return err
	})

	if err := g.Wait(); err != nil {
		return nil, err
	}

	if err := me.EnsureActive(); err != nil {
		return nil, err
	}

	ids := collectIDs(userID, relations, channels)

	var (
		users          []*user.Public
		presences      map[uuid.UUID]gateway.Presence
		blockedPeerIDs []uuid.UUID
	)

	g2, gctx2 := errgroup.WithContext(ctx)

	g2.Go(func() (err error) {
		if len(ids.users) == 0 {
			return nil
		}
		users, err = s.userRepo.ListPublicByIDs(gctx2, ids.users)
		return err
	})

	g2.Go(func() error {
		if len(ids.presence) == 0 {
			return nil
		}
		p, err := s.gatewayCache.GetPresenceByUserIDs(gctx2, ids.presence)
		if err != nil {
			slog.WarnContext(gctx2, "bootstrap: presence lookup failed", "err", err)
			return nil
		}
		presences = p
		return nil
	})

	g2.Go(func() (err error) {
		if len(ids.channelPeers) == 0 {
			blockedPeerIDs = []uuid.UUID{}
			return nil
		}
		blockedPeerIDs, err = s.userBlockRepo.ListOutgoingIDsAmong(gctx2, userID, ids.channelPeers)
		return err
	})

	if err := g2.Wait(); err != nil {
		return nil, err
	}

	peers := make([]*user.Peer, 0, len(users))
	for _, pu := range users {
		peers = append(peers, &user.Peer{User: pu, Presence: presences[pu.ID]})
	}

	return &Result{
		Me:             me,
		Relations:      relations,
		Channels:       channels,
		Peers:          peers,
		BlockedPeerIDs: blockedPeerIDs,
	}, nil
}

type lookupIDs struct {
	users        []uuid.UUID
	presence     []uuid.UUID
	channelPeers []uuid.UUID
}

func collectIDs(
	userID uuid.UUID,
	relations []*relation.Relation,
	channels []*channel.Membership,
) lookupIDs {
	users := make(idSet)
	presence := make(idSet)
	channelPeers := make(idSet)

	for _, r := range relations {
		peerID := r.PeerID(userID)
		users.add(peerID)
		if r.Type == relation.TypeFriend {
			presence.add(peerID)
		}
	}

	for _, c := range channels {
		users.add(c.PeerIDs...)
		presence.add(c.PeerIDs...)
		channelPeers.add(c.PeerIDs...)
	}

	return lookupIDs{
		users:        users.slice(),
		presence:     presence.slice(),
		channelPeers: channelPeers.slice(),
	}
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
