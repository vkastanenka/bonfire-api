package channel

import (
	"context"
	"time"

	"bonfire-api/internal/db"

	"github.com/google/uuid"
)

type Membership struct {
	Channel *Channel
	Member  *Member
	PeerIDs []uuid.UUID
}

type MemberRepository struct {
	store *db.Store
}

func NewMemberRepository(store *db.Store) *MemberRepository {
	return &MemberRepository{
		store: store,
	}
}

func (r *MemberRepository) CreateBatch(ctx context.Context, members []*Member) (int64, error) {
	if len(members) == 0 {
		return 0, nil
	}

	params := make([]db.ChannelMemberCreateBatchParams, 0, len(members))
	for _, m := range members {
		if m == nil {
			continue
		}
		params = append(params, db.ChannelMemberCreateBatchParams{
			ChannelID:         db.ToUUID(m.ChannelID),
			UserID:            db.ToUUID(m.UserID),
			LastReadMessageID: db.ToUUIDPtr(m.LastReadMessageID),
			CreatedAt:         db.ToTimestamptz(m.CreatedAt),
			UpdatedAt:         db.ToTimestamptz(m.UpdatedAt),
			MutedUntil:        db.ToTimestamptzPtr(m.MutedUntil),
			PinnedAt:          db.ToTimestamptzPtr(m.PinnedAt),
			UnreadCount:       int32(m.UnreadCount),
			IsVisible:         m.IsVisible,
		})
	}
	if len(params) == 0 {
		return 0, nil
	}

	copied, err := r.store.ChannelMemberCreateBatch(ctx, params)
	if err != nil {
		return 0, db.NewError(err, db.ResourceChannelMember)
	}

	return copied, nil
}

func (r *MemberRepository) Get(ctx context.Context, channelID, userID uuid.UUID) (*Member, error) {
	row, err := r.store.ChannelMemberGet(ctx, db.ChannelMemberGetParams{
		ChannelID: db.ToUUID(channelID),
		UserID:    db.ToUUID(userID),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceChannelMember)
	}

	return channelMemberFromRow(row), nil
}

func (r *MemberRepository) ListVisibleByUserID(
	ctx context.Context,
	userID uuid.UUID,
	limit int,
) ([]*Membership, error) {
	rows, err := r.store.ChannelMemberListVisibleByUserID(ctx, db.ChannelMemberListVisibleByUserIDParams{
		UserID:   db.ToUUID(userID),
		LimitVal: int32(limit),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceChannelMember)
	}

	items := make([]*Membership, 0, len(rows))
	for _, row := range rows {
		peerIDs := make([]uuid.UUID, 0, len(row.PeerIds))
		for _, id := range row.PeerIds {
			peerIDs = append(peerIDs, db.FromUUID(id))
		}

		items = append(items, &Membership{
			Member:  channelMemberFromRow(row.ChannelMember),
			Channel: channelFromRow(row.Channel),
			PeerIDs: peerIDs,
		})
	}

	return items, nil
}

func (r *MemberRepository) UpdateIsVisible(
	ctx context.Context,
	channelID, userID uuid.UUID,
	isVisible bool,
	updatedAt time.Time,
) (*Member, error) {
	row, err := r.store.ChannelMemberUpdateIsVisible(ctx, db.ChannelMemberUpdateIsVisibleParams{
		ChannelID: db.ToUUID(channelID),
		UserID:    db.ToUUID(userID),
		IsVisible: isVisible,
		UpdatedAt: db.ToTimestamptz(updatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceChannelMember)
	}

	return channelMemberFromRow(row), nil
}

func (r *MemberRepository) UpdateLastReadMessage(
	ctx context.Context,
	channelID, userID, messageID uuid.UUID,
	updatedAt time.Time,
) (*Member, error) {
	row, err := r.store.ChannelMemberUpdateLastReadMessage(ctx, db.ChannelMemberUpdateLastReadMessageParams{
		ChannelID: db.ToUUID(channelID),
		UserID:    db.ToUUID(userID),
		MessageID: db.ToUUID(messageID),
		UpdatedAt: db.ToTimestamptz(updatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceChannelMember)
	}

	return channelMemberFromRow(row), nil
}

func (r *MemberRepository) UpdateMutedUntil(
	ctx context.Context,
	channelID, userID uuid.UUID,
	mutedUntil *time.Time,
	updatedAt time.Time,
) (*Member, error) {
	row, err := r.store.ChannelMemberUpdateMutedUntil(ctx, db.ChannelMemberUpdateMutedUntilParams{
		ChannelID:  db.ToUUID(channelID),
		UserID:     db.ToUUID(userID),
		MutedUntil: db.ToTimestamptzPtr(mutedUntil),
		UpdatedAt:  db.ToTimestamptz(updatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceChannelMember)
	}

	return channelMemberFromRow(row), nil
}

func (r *MemberRepository) UpdatePinnedAt(
	ctx context.Context,
	channelID, userID uuid.UUID,
	pinnedAt *time.Time,
	updatedAt time.Time,
) (*Member, error) {
	row, err := r.store.ChannelMemberUpdatePinnedAt(ctx, db.ChannelMemberUpdatePinnedAtParams{
		ChannelID: db.ToUUID(channelID),
		UserID:    db.ToUUID(userID),
		PinnedAt:  db.ToTimestamptzPtr(pinnedAt),
		UpdatedAt: db.ToTimestamptz(updatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceChannelMember)
	}

	return channelMemberFromRow(row), nil
}

func (r *MemberRepository) IncrementPeersUnreadCount(
	ctx context.Context,
	channelID, userID uuid.UUID,
	incrementAmount int,
	updatedAt time.Time,
) ([]*Member, error) {
	rows, err := r.store.ChannelMemberIncrementPeersUnreadCount(ctx, db.ChannelMemberIncrementPeersUnreadCountParams{
		IncrementAmount: int32(incrementAmount),
		ChannelID:       db.ToUUID(channelID),
		UserID:          db.ToUUID(userID),
		UpdatedAt:       db.ToTimestamptz(updatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceChannelMember)
	}

	return channelMembersFromRows(rows), nil
}

func channelMemberFromRow(row db.ChannelMember) *Member {
	return ReconstituteMember(
		db.FromUUID(row.ChannelID),
		db.FromUUID(row.UserID),
		db.FromUUIDPtr(row.LastReadMessageID),
		db.FromTimestamptzPtr(row.PinnedAt),
		db.FromTimestamptzPtr(row.MutedUntil),
		int(row.UnreadCount),
		row.IsVisible,
		db.FromTimestamptz(row.CreatedAt),
		db.FromTimestamptz(row.UpdatedAt),
	)
}

func channelMembersFromRows(rows []db.ChannelMember) []*Member {
	if len(rows) == 0 {
		return nil
	}

	members := make([]*Member, 0, len(rows))
	for _, row := range rows {
		members = append(members, channelMemberFromRow(row))
	}

	return members
}
