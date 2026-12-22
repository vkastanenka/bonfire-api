package gateway

import (
	"bonfire-api/internal/redisx"
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
)

const (
	sweepBatchSize   = 100
	sweepConcurrency = 10
	sweepLease       = 30 * time.Second
)

// EventsChannel returns the pub/sub channel for a hub's events.
func EventsChannel(hubID uuid.UUID) string {
	return "gateway:hub:" + hubID.String() + ":events:v1"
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

// SubscribeToEvents subscribes to the hub's event channel.
func (s *Service) SubscribeToEvents(ctx context.Context, hubID uuid.UUID) (*redisx.Subscription, error) {
	return s.pubsub.Subscribe(ctx, EventsChannel(hubID))
}

// RegisterClient records the session's route and presence.
func (s *Service) RegisterClient(
	ctx context.Context,
	hubID, userID, sessionID uuid.UUID,
	p Presence,
) (RegisterClientResult, error) {
	return s.cache.RegisterClient(ctx, hubID, userID, sessionID, p)
}

// AnnounceRegistration closes a replaced connection and notifies friends of visible changes.
func (s *Service) AnnounceRegistration(ctx context.Context, userID, sessionID uuid.UUID, res RegisterClientResult) {
	if res.PrevHubID != uuid.Nil {
		if err := s.broadcaster.CloseSession(ctx, res.PrevHubID, sessionID,
			closeCodeSessionReplaced, "session replaced"); err != nil {
			slog.ErrorContext(ctx, "failed to close replaced session", "user_id", userID, "error", err)
		}
	}

	current := res.NewPresence.Public()
	if res.PrevPresence.Public() == current {
		return
	}

	// TODO: Figure out friends / members logic
	friendIDs, _, err := s.relationCache.GetFriendChannels(ctx, userID)
	if err != nil {
		slog.ErrorContext(ctx, "failed to load friends", "user_id", userID, "error", err)
		return
	}
	if len(friendIDs) == 0 {
		return
	}

	payload := presenceUpdate{Presence: current}
	if err := s.broadcaster.ToUsers(ctx, friendIDs, EventUserPresenceUpdated, payload); err != nil {
		slog.ErrorContext(ctx, "failed to broadcast presence", "user_id", userID, "error", err)
	}
}

// UnregisterClient removes the session's route; the sweeper handles going offline.
func (s *Service) UnregisterClient(ctx context.Context, hubID, userID, sessionID uuid.UUID) error {
	return s.cache.UnregisterClient(ctx, hubID, userID, sessionID)
}

func (s *Service) RemoveBatchClients(ctx context.Context, hubID uuid.UUID, clientRefs []ClientRef) error {
	return s.cache.RemoveBatchClients(ctx, hubID, clientRefs)
}

func (s *Service) Heartbeat(ctx context.Context, hubID uuid.UUID, entries []HeartbeatEntry) []HeartbeatOutcome {
	return s.cache.Heartbeat(ctx, hubID, entries)
}

// SweepPresence processes due offline checks until the backlog is drained.
func (s *Service) SweepPresence(ctx context.Context) error {
	for ctx.Err() == nil {
		ids, lease, err := s.cache.ClaimDue(ctx, sweepBatchSize, sweepLease)
		if err != nil {
			return err
		}

		var g errgroup.Group
		g.SetLimit(sweepConcurrency)
		for _, id := range ids {
			g.Go(func() error {
				// Failures stay in the set and retry after the lease.
				if err := s.sweepUser(ctx, id); err != nil {
					slog.WarnContext(ctx, "presence sweep failed", "user_id", id, "error", err)
				} else if err := s.cache.AckDue(ctx, id, lease); err != nil {
					slog.WarnContext(ctx, "presence ack failed", "user_id", id, "error", err)
				}
				return nil
			})
		}
		_ = g.Wait()

		if len(ids) < sweepBatchSize {
			break
		}
	}
	return nil
}
func (s *Service) sweepUser(ctx context.Context, id string) error {
	userID, err := uuid.Parse(id)
	if err != nil {
		return nil // Unusable entry: let it be removed.
	}

	offline, err := s.cache.ExpirePresence(ctx, userID)
	if err != nil || !offline {
		return err
	}

	friendIDs, _, err := s.relationCache.GetFriendChannels(ctx, userID)
	if err != nil || len(friendIDs) == 0 {
		return err
	}

	return s.broadcaster.ToUsers(ctx, friendIDs, EventUserPresenceUpdated,
		presenceUpdate{Presence: PresenceOffline})
}

// UpdatePresence applies a user's chosen presence and notifies those affected.
func (s *Service) UpdatePresence(ctx context.Context, userID uuid.UUID, p Presence) error {
	if !p.IsValid() || p.IsOffline() {
		return ErrInvalidPayload
	}
	prev, err := s.cache.SetPresence(ctx, userID, p)
	if err != nil || prev == PresenceOffline { // Offline: no live presence.
		return err
	}

	payload := presenceUpdate{Presence: p}
	if err := s.broadcaster.ToUser(ctx, userID, EventUserPresenceUpdated, payload); err != nil {
		return err
	}
	if prev.Public() == p.Public() {
		return nil
	}

	friendIDs, _, err := s.relationCache.GetFriendChannels(ctx, userID)
	if err != nil {
		return err
	}
	payload.Presence = p.Public()
	return s.broadcaster.ToUsers(ctx, friendIDs, EventUserPresenceUpdated, payload)
}

// encodeMessage builds a wire frame carrying payload as its data.
func encodeMessage(msgType, requestID string, payload any) ([]byte, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return json.Marshal(Message{Type: msgType, Data: data, RequestID: requestID})
}
