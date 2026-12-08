package block

import (
	"context"
	"time"

	"bonfire-api/internal/db"

	"github.com/google/uuid"
)

type Repository struct {
	store *db.Store
}

func NewRepository(store *db.Store) *Repository {
	return &Repository{store: store}
}

func (r *Repository) Create(
	ctx context.Context,
	blockerID,
	blockedID uuid.UUID,
	createdAt time.Time,
) (*UserBlock, error) {
	row, err := r.store.UserBlockCreate(ctx, db.UserBlockCreateParams{
		BlockerID: db.ToUUID(blockerID),
		BlockedID: db.ToUUID(blockedID),
		CreatedAt: db.ToTimestamptz(createdAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUserBlock)
	}

	return userBlockFromRow(row), nil
}

func (r *Repository) Get(
	ctx context.Context,
	blockerID,
	blockedID uuid.UUID,
) (*UserBlock, error) {
	row, err := r.store.UserBlockGet(ctx, db.UserBlockGetParams{
		BlockerID: db.ToUUID(blockerID),
		BlockedID: db.ToUUID(blockedID),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUserBlock)
	}

	return userBlockFromRow(row), nil
}

func (r *Repository) ExistsEitherDirection(
	ctx context.Context,
	user1ID,
	user2ID uuid.UUID,
) (bool, error) {
	exists, err := r.store.UserBlockExistsEitherDirection(ctx, db.UserBlockExistsEitherDirectionParams{
		User1ID: db.ToUUID(user1ID),
		User2ID: db.ToUUID(user2ID),
	})
	if err != nil {
		return false, db.NewError(err, db.ResourceUserBlock)
	}

	return exists, nil
}

func (r *Repository) ListOutgoingUserIDs(
	ctx context.Context,
	userID uuid.UUID,
	limit int,
) ([]uuid.UUID, error) {
	rows, err := r.store.UserBlockListOutgoingIDs(ctx, db.UserBlockListOutgoingIDsParams{
		UserID:   db.ToUUID(userID),
		LimitVal: int32(limit),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUserBlock)
	}

	return db.FromUUIDs(rows), nil
}

func (r *Repository) ListIncomingUserIDs(
	ctx context.Context,
	userID uuid.UUID,
	limit int,
) ([]uuid.UUID, error) {
	rows, err := r.store.UserBlockListIncomingIDs(ctx, db.UserBlockListIncomingIDsParams{
		UserID:   db.ToUUID(userID),
		LimitVal: int32(limit),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUserBlock)
	}

	return db.FromUUIDs(rows), nil
}

func (r *Repository) ListOutgoingIDsAmong(
	ctx context.Context,
	userID uuid.UUID,
	peerIDs []uuid.UUID,
) ([]uuid.UUID, error) {
	rows, err := r.store.UserBlockListOutgoingIDsAmong(ctx, db.UserBlockListOutgoingIDsAmongParams{
		UserID:  db.ToUUID(userID),
		PeerIds: db.ToUUIDs(peerIDs),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUserBlock)
	}

	return db.FromUUIDs(rows), nil
}

func (r *Repository) CountOutgoing(
	ctx context.Context,
	userID uuid.UUID,
) (int, error) {
	count, err := r.store.UserBlockCountOutgoing(ctx, db.ToUUID(userID))
	if err != nil {
		return 0, db.NewError(err, db.ResourceUserBlock)
	}

	return int(count), nil
}

func (r *Repository) CountIncoming(
	ctx context.Context,
	userID uuid.UUID,
) (int, error) {
	count, err := r.store.UserBlockCountIncoming(ctx, db.ToUUID(userID))
	if err != nil {
		return 0, db.NewError(err, db.ResourceUserBlock)
	}

	return int(count), nil
}

func (r *Repository) Delete(
	ctx context.Context,
	blockerID,
	blockedID uuid.UUID,
) (int64, error) {
	rowsAffected, err := r.store.UserBlockDelete(ctx, db.UserBlockDeleteParams{
		BlockerID: db.ToUUID(blockerID),
		BlockedID: db.ToUUID(blockedID),
	})
	if err != nil {
		return 0, db.NewError(err, db.ResourceUserBlock)
	}

	return rowsAffected, nil
}

func (r *Repository) DeleteAllByUserID(
	ctx context.Context,
	userID uuid.UUID,
) (int64, error) {
	rowsAffected, err := r.store.UserBlockDeleteAllByUserID(ctx, db.ToUUID(userID))
	if err != nil {
		return 0, db.NewError(err, db.ResourceUserBlock)
	}

	return rowsAffected, nil
}

func userBlockFromRow(row db.UserBlock) *UserBlock {
	return Reconstitute(
		db.FromUUID(row.BlockerID),
		db.FromUUID(row.BlockedID),
		db.FromTimestamptz(row.CreatedAt),
	)
}
