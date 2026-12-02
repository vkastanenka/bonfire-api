package channel

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

const (
	// VisibleMemberCacheLimit is the most visible memberships cached per user (the friend cap).
	VisibleMemberCacheLimit = 1000

	cacheReadTimeout  = 500 * time.Millisecond
	cacheWriteTimeout = 2 * time.Second
)

type CachedMemberRepository struct {
	cache *MemberCache
	repo  *MemberRepository
}

func NewCachedMemberRepository(cache *MemberCache, repo *MemberRepository) *CachedMemberRepository {
	return &CachedMemberRepository{cache: cache, repo: repo}
}

// GetVisibleByUserID returns all of a user's visible memberships.
func (r *CachedMemberRepository) GetVisibleByUserID(
	ctx context.Context,
	userID uuid.UUID,
) (map[uuid.UUID]*Member, error) {
	if r.cache != nil {
		readCtx, cancel := context.WithTimeout(ctx, cacheReadTimeout)
		members, loaded, err := r.cache.GetVisibleByUserID(readCtx, userID)
		cancel()

		switch {
		case err != nil:
			slog.WarnContext(ctx, "member cache read failed, falling back to database",
				slog.String("user_id", userID.String()),
				slog.Any("error", err),
			)
		case loaded:
			return members, nil
		}
	}

	rows, err := r.repo.ListVisibleByUserID(ctx, userID, VisibleMemberCacheLimit+1)
	if err != nil {
		return nil, err
	}

	members := make(map[uuid.UUID]*Member, len(rows))
	for _, m := range rows {
		if m != nil {
			members[m.ChannelID] = m
		}
	}

	if r.cache == nil || len(rows) > VisibleMemberCacheLimit {
		return members, nil
	}

	cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cacheWriteTimeout)
	defer cancel()

	if err := r.cache.SetVisibleByUserID(cacheCtx, userID, members); err != nil {
		slog.WarnContext(cacheCtx, "member cache populate failed after database read",
			slog.String("user_id", userID.String()),
			slog.Int("count", len(members)),
			slog.Any("error", err),
		)
	}
	return members, nil
}
