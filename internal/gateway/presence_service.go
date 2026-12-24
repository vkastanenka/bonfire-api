package gateway

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
)

const (
	sweepPeriod      = 2 * time.Second
	sweepTimeout     = 10 * time.Second
	sweepLease       = 30 * time.Second
	sweepBatchSize   = 100
	sweepConcurrency = 10
)

type relationCache interface {
	GetFriendChannels(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, map[uuid.UUID]uuid.UUID, error)
}

// PresenceService manages presence changes and notifies those affected.
type PresenceService struct {
	sessions    *SessionStore
	broadcaster *Broadcaster
	relations   relationCache
}

type presenceUpdateOut struct {
	UserID   uuid.UUID `json:"user_id"`
	Presence Presence  `json:"presence"`
}

// NewPresenceService returns a PresenceService.
func NewPresenceService(sessions *SessionStore, broadcaster *Broadcaster, relations relationCache) *PresenceService {
	return &PresenceService{sessions: sessions, broadcaster: broadcaster, relations: relations}
}

// Run sweeps for users who have gone offline until ctx is canceled.
func (p *PresenceService) Run(ctx context.Context) {
	ticker := time.NewTicker(sweepPeriod)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweepCtx, cancel := context.WithTimeout(ctx, sweepTimeout)
			if err := p.sweep(sweepCtx); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "presence sweep failed", "error", err)
			}
			cancel()
		}
	}
}

// announce notifies friends if a registration changed the user's visible presence.
func (p *PresenceService) announce(ctx context.Context, userID uuid.UUID, res registerResult) {
	current := res.newPresence.Public()
	if res.prevPresence.Public() == current {
		return
	}
	if err := p.notifyFriends(ctx, userID, current); err != nil {
		slog.ErrorContext(ctx, "failed to announce presence", "user_id", userID, "error", err)
	}
}

// update applies a user's chosen presence and notifies those affected.
func (p *PresenceService) update(ctx context.Context, userID uuid.UUID, presence Presence) error {
	if !presence.IsValid() || presence.IsOffline() {
		return errInvalidMessagePayload
	}
	prev, err := p.sessions.setPresence(ctx, userID, presence)
	if err != nil || prev == PresenceOffline {
		return err
	}

	payload := presenceUpdateOut{UserID: userID, Presence: presence}
	if err := p.broadcaster.ToUser(ctx, userID, msgPresenceUpdated, payload); err != nil {
		return err
	}
	if prev.Public() == presence.Public() {
		return nil
	}
	return p.notifyFriends(ctx, userID, presence.Public())
}

// sweep processes due offline checks until the backlog is drained.
func (p *PresenceService) sweep(ctx context.Context) error {
	for ctx.Err() == nil {
		ids, lease, err := p.sessions.claimDue(ctx, sweepBatchSize, sweepLease)
		if err != nil {
			return err
		}

		var g errgroup.Group
		g.SetLimit(sweepConcurrency)
		for _, id := range ids {
			g.Go(func() error {
				// Failures stay in the set and retry after the lease.
				if err := p.sweepUser(ctx, id); err != nil {
					slog.WarnContext(ctx, "presence sweep failed", "user_id", id, "error", err)
				} else if err := p.sessions.ackDue(ctx, id, lease); err != nil {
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

func (p *PresenceService) sweepUser(ctx context.Context, id string) error {
	userID, err := uuid.Parse(id)
	if err != nil {
		return nil // Unusable entry: let it be removed.
	}

	offline, err := p.sessions.expirePresence(ctx, userID)
	if err != nil || !offline {
		return err
	}
	return p.notifyFriends(ctx, userID, PresenceOffline)
}

func (p *PresenceService) notifyFriends(ctx context.Context, userID uuid.UUID, presence Presence) error {
	// TODO: Figure out friends / members logic
	friendIDs, _, err := p.relations.GetFriendChannels(ctx, userID)
	if err != nil {
		return err
	}
	return p.broadcaster.ToUsers(ctx, friendIDs, msgPresenceUpdated,
		presenceUpdateOut{UserID: userID, Presence: presence})
}
