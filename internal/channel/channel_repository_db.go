package channel

import (
	"context"
	"time"

	"bonfire-api/internal/db"

	"github.com/google/uuid"
)

type ChannelRepository struct {
	store *db.Store
}

func NewChannelRepository(store *db.Store) *ChannelRepository {
	return &ChannelRepository{
		store: store,
	}
}

func (r *ChannelRepository) Create(ctx context.Context, ch *Channel) (*Channel, error) {
	row, err := r.store.ChannelCreate(ctx, db.ChannelCreateParams{
		ID:            db.ToUUID(ch.ID),
		LastMessageID: db.ToUUIDPtr(ch.LastMessageID),
		UpdatedAt:     db.ToTimestamptz(ch.UpdatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceChannel)
	}

	return channelFromRow(row), nil
}

func (r *ChannelRepository) Get(ctx context.Context, id uuid.UUID) (*Channel, error) {
	row, err := r.store.ChannelGet(ctx, db.ToUUID(id))
	if err != nil {
		return nil, db.NewError(err, db.ResourceChannel)
	}

	return channelFromRow(row), nil
}

func (r *ChannelRepository) GetForShare(ctx context.Context, id uuid.UUID) (*Channel, error) {
	row, err := r.store.ChannelGetForShare(ctx, db.ToUUID(id))
	if err != nil {
		return nil, db.NewError(err, db.ResourceChannel)
	}

	return channelFromRow(row), nil
}

func (r *ChannelRepository) GetForNoKeyUpdate(ctx context.Context, id uuid.UUID) (*Channel, error) {
	row, err := r.store.ChannelGetForNoKeyUpdate(ctx, db.ToUUID(id))
	if err != nil {
		return nil, db.NewError(err, db.ResourceChannel)
	}

	return channelFromRow(row), nil
}

func (r *ChannelRepository) ListByIDs(ctx context.Context, ids []uuid.UUID) ([]*Channel, error) {
	if len(ids) == 0 {
		return nil, nil
	}

	rows, err := r.store.ChannelListByIDs(ctx, db.ToUUIDs(ids))
	if err != nil {
		return nil, db.NewError(err, db.ResourceChannel)
	}

	return channelsFromRows(rows), nil
}

func (r *ChannelRepository) UpdateLastMessage(
	ctx context.Context,
	id uuid.UUID,
	lastMessageID uuid.UUID,
	updatedAt time.Time,
) (*Channel, error) {
	row, err := r.store.ChannelUpdateLastMessage(ctx, db.ChannelUpdateLastMessageParams{
		ID:            db.ToUUID(id),
		LastMessageID: db.ToUUID(lastMessageID),
		UpdatedAt:     db.ToTimestamptz(updatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceChannel)
	}

	return channelFromRow(row), nil
}

func (r *ChannelRepository) RewindLastMessage(
	ctx context.Context,
	id uuid.UUID,
	deletedMessageID uuid.UUID,
	updatedAt time.Time,
) (*Channel, error) {
	row, err := r.store.ChannelRewindLastMessage(ctx, db.ChannelRewindLastMessageParams{
		ID:               db.ToUUID(id),
		DeletedMessageID: db.ToUUID(deletedMessageID),
		UpdatedAt:        db.ToTimestamptz(updatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceChannel)
	}

	return channelFromRow(row), nil
}

func channelFromRow(row db.Channel) *Channel {
	return Reconstitute(
		db.FromUUID(row.ID),
		db.FromUUIDPtr(row.LastMessageID),
		db.FromTimestamptz(row.UpdatedAt),
	)
}

func channelsFromRows(rows []db.Channel) []*Channel {
	if len(rows) == 0 {
		return nil
	}

	channels := make([]*Channel, 0, len(rows))
	for _, row := range rows {
		channels = append(channels, channelFromRow(row))
	}

	return channels
}
