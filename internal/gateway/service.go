package gateway

import (
	"bonfire-api/internal/redis"
	"context"
	"log/slog"

	"github.com/google/uuid"
)

func EventsPubSubChannel(id uuid.UUID) string {
	return "gateway:" + id.String() + ":events"
}

type Service struct {
	cache         *Cache
	broadcaster   *Broadcaster
	pubsub        pubSub
	relationCache relationCache
}

func NewService(
	cache *Cache,
	broadcaster *Broadcaster,
	pubsub pubSub,
	relationCache relationCache,
) *Service {
	return &Service{
		cache:         cache,
		broadcaster:   broadcaster,
		pubsub:        pubsub,
		relationCache: relationCache,
	}
}

type PrintTicketParams struct {
	UserID    uuid.UUID
	SessionID uuid.UUID
}

func (s *Service) PrintTicket(ctx context.Context, p PrintTicketParams) (uuid.UUID, error) {
	ticket := uuid.New()

	if err := s.cache.PrintTicket(ctx, ticket, p.UserID, p.SessionID); err != nil {
		return uuid.UUID{}, err
	}

	return ticket, nil
}

func (s *Service) PunchTicket(ctx context.Context, id uuid.UUID) (uuid.UUID, uuid.UUID, error) {
	return s.cache.PunchTicket(ctx, id)
}

func (s *Service) SubscribeToEvents(ctx context.Context, hubID uuid.UUID) (*redis.Subscription, error) {
	eventsChannel := EventsPubSubChannel(hubID)

	sub, err := s.pubsub.Subscribe(ctx, eventsChannel)
	if err != nil {
		return nil, err
	}

	return sub, nil
}

func (s *Service) RegisterClient(
	ctx context.Context,
	hubID, userID, sessionID uuid.UUID,
	p Presence,
) error {
	wasOffline, err := s.cache.RegisterClient(ctx, hubID, userID, sessionID, p)
	if err != nil {
		return err
	}

	// in Service.RegisterClient, after the cache call:
	if res.Change.Previous.Visible() != res.Change.Current.Visible() {
		// broadcast res.Change.Current.Visible() to friends
	}
	if res.ReplacedHub != uuid.Nil {
		// publish a close directive (session replaced) to res.ReplacedHub
	}

	if wasOffline {
		friendIDs, _, err := s.relationCache.GetFriendChannels(ctx, userID)
		if err != nil {
			return err
		}

		if len(friendIDs) == 0 {
			return nil
		}

		payload := EventUserPresenceUpdatedPayload{
			UserID:   userID.String(),
			Presence: p.String(),
		}

		broadcastErr := s.broadcaster.ToUsers(ctx, friendIDs, EventUserPresenceUpdated, payload)
		if broadcastErr != nil {
			slog.ErrorContext(ctx, "failed to broadcast presence update on register", "user_id", userID, "error", broadcastErr)
		}
	}

	return nil
}

func (s *Service) UnregisterClient(ctx context.Context, hubID, userID, sessionID uuid.UUID) error {
	wentOffline, err := s.cache.UnregisterClient(ctx, hubID, userID, sessionID)
	if err != nil {
		return err
	}

	if wentOffline {
		friendIDs, _, err := s.relationCache.GetFriendChannels(ctx, userID)
		if err != nil {
			return err
		}

		if len(friendIDs) == 0 {
			return nil
		}

		payload := EventUserPresenceUpdatedPayload{
			UserID:   userID.String(),
			Presence: PresenceOffline.String(),
		}

		broadcastErr := s.broadcaster.ToUsers(ctx, friendIDs, EventUserPresenceUpdated, payload)
		if broadcastErr != nil {
			slog.ErrorContext(ctx, "failed to broadcast presence update on unregister", "user_id", userID, "error", broadcastErr)
		}
	}

	return nil
}

func (s *Service) RemoveBatchClients(ctx context.Context, hubID uuid.UUID, clientRefs []ClientRef) error {
	return s.cache.RemoveBatchClients(ctx, hubID, clientRefs)
}

func (s *Service) Heartbeat(ctx context.Context, hubID uuid.UUID, entries []HeartbeatEntry) []HeartbeatOutcome {
	return s.cache.Heartbeat(ctx, hubID, entries)
}
