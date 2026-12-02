package channel

import (
	"bonfire-api/internal/db"
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

const (
	invalidateCacheTimeout = 2 * time.Second
	broadcastTimeout       = 2 * time.Second
)

type MemberService struct {
	cache       *MemberCache
	repo        *MemberRepository
	cachedRepo  *CachedMemberRepository
	broadcaster Broadcaster
}

func NewMemberService(
	cache *MemberCache,
	repo *MemberRepository,
	cachedRepo *CachedMemberRepository,
	broadcaster Broadcaster,
) *MemberService {
	return &MemberService{
		cache:       cache,
		repo:        repo,
		cachedRepo:  cachedRepo,
		broadcaster: broadcaster,
	}
}

// Hide updates the visibility of a channel member to false.
func (s *MemberService) Hide(ctx context.Context, channelID, userID uuid.UUID) error {
	mem, err := s.repo.UpdateIsVisible(ctx, channelID, userID, false, time.Now())
	if err != nil {
		return err
	}

	s.invalidateVisible(ctx, mem.UserID)
	s.broadcastToUser(ctx, mem.UserID, mem.ChannelID, MessageMemberHidden,
		newMessageMemberHiddenPayload(mem.ChannelID))
	return nil
}

// UpdateLastReadMessage updates a member's last read message id and timestamp.
func (s *MemberService) UpdateLastReadMessage(ctx context.Context, channelID, userID, lastReadMessageID uuid.UUID) (*Member, error) {
	mem, err := s.repo.UpdateLastReadMessage(ctx, channelID, userID, lastReadMessageID, time.Now())
	if err != nil {
		if db.IsNotFoundError(err) {
			return nil, ErrMemberOrMessageNotFound()
		}
		return nil, err
	}

	s.invalidateIfVisible(ctx, mem)

	if mem.LastReadMessageID != nil {
		s.broadcastToUser(ctx, mem.UserID, mem.ChannelID, MessageMemberLastReadMessageUpdated,
			newMessageMemberLastReadMessageUpdatedPayload(
				mem.ChannelID,
				*mem.LastReadMessageID,
				mem.LastReadMessageAt,
				mem.MentionCount,
				mem.UpdatedAt,
			))
	}

	return mem, nil
}

// UpdatePinnedAt updates a member's pinned at timestamp.
func (s *MemberService) UpdatePinnedAt(ctx context.Context, channelID, userID uuid.UUID, isPinned bool) (*Member, error) {
	var pinnedAt *time.Time
	now := time.Now()

	if isPinned {
		pinnedAt = &now
	}

	mem, err := s.repo.UpdatePinnedAt(
		ctx,
		channelID,
		userID,
		pinnedAt,
		now,
	)
	if err != nil {
		return nil, err
	}

	s.invalidateIfVisible(ctx, mem)
	s.broadcastToUser(ctx, mem.UserID, mem.ChannelID, MessageMemberPinnedAtUpdated,
		newMessageMemberPinnedAtUpdatedPayload(mem.ChannelID, mem.PinnedAt, mem.UpdatedAt))
	return mem, nil
}

// UpdateMutedUntil updates a member's muted until timestamp.
func (s *MemberService) UpdateMutedUntil(
	ctx context.Context,
	channelID, userID uuid.UUID,
	rawDuration *string,
) (*Member, error) {
	var mutedUntil *time.Time
	now := time.Now()

	if rawDuration != nil {
		muteDuration, err := ParseMuteDurationString(*rawDuration)
		if err != nil {
			return nil, err
		}

		calculated, err := muteDuration.CalculateUntil(now)
		if err != nil {
			return nil, err
		}
		mutedUntil = calculated
	}

	mem, err := s.repo.UpdateMutedUntil(
		ctx,
		channelID,
		userID,
		mutedUntil,
		now,
	)
	if err != nil {
		return nil, err
	}

	s.invalidateIfVisible(ctx, mem)
	s.broadcastToUser(ctx, mem.UserID, mem.ChannelID, MessageMemberMutedUntilUpdated,
		newMessageMemberMutedUntilUpdatedPayload(mem.ChannelID, mem.MutedUntil, mem.UpdatedAt))
	return mem, nil
}

// invalidateVisible drops a user's cached visible memberships after a committed change.
func (s *MemberService) invalidateVisible(ctx context.Context, userID uuid.UUID) {
	if s.cache == nil {
		return
	}

	cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), invalidateCacheTimeout)
	defer cancel()

	if err := s.cache.RemoveVisibleByUserID(cacheCtx, userID); err != nil {
		slog.ErrorContext(cacheCtx, "failed to invalidate visible member cache",
			slog.String("user_id", userID.String()),
			slog.Any("error", err),
		)
	}
}

// invalidateIfVisible drops the cached hash only when the changed member is in it.
func (s *MemberService) invalidateIfVisible(ctx context.Context, m *Member) {
	if m.IsVisible {
		s.invalidateVisible(ctx, m.UserID)
	}
}

// broadcastToUser sends a best-effort message to all of a user's sessions.
func (s *MemberService) broadcastToUser(
	ctx context.Context,
	userID, channelID uuid.UUID,
	msgType string,
	payload any,
) {
	bCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), broadcastTimeout)
	defer cancel()

	if err := s.broadcaster.ToUser(bCtx, userID, msgType, payload); err != nil {
		slog.WarnContext(bCtx, "failed to broadcast member message",
			slog.String("type", msgType),
			slog.String("user_id", userID.String()),
			slog.String("channel_id", channelID.String()),
			slog.Any("error", err),
		)
	}
}
