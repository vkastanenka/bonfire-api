package relation

import (
	"bonfire-api/internal/db"
	"context"
	"time"

	"github.com/google/uuid"
)

type Counts struct {
	Total    int
	Incoming int
	Outgoing int
}

type Repository struct {
	store *db.Store
}

func NewRepository(store *db.Store) *Repository {
	return &Repository{store: store}
}

func (r *Repository) CreatePending(
	ctx context.Context,
	user1ID,
	user2ID,
	actorID uuid.UUID,
	since time.Time,
) (*Relation, error) {
	row, err := r.store.RelationCreatePending(ctx, db.RelationCreatePendingParams{
		User1ID: db.ToUUID(user1ID),
		User2ID: db.ToUUID(user2ID),
		ActorID: db.ToUUID(actorID),
		Since:   db.ToTimestamptz(since),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceRelation)
	}

	return relationFromRow(row), nil
}

func (r *Repository) Accept(
	ctx context.Context,
	user1ID,
	user2ID,
	acceptorID uuid.UUID,
	since time.Time,
) (*Relation, error) {
	row, err := r.store.RelationAccept(ctx, db.RelationAcceptParams{
		User1ID:    db.ToUUID(user1ID),
		User2ID:    db.ToUUID(user2ID),
		AcceptorID: db.ToUUID(acceptorID),
		Since:      db.ToTimestamptz(since),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceRelation)
	}

	return relationFromRow(row), nil
}

func (r *Repository) Get(ctx context.Context, user1ID, user2ID uuid.UUID) (*Relation, error) {
	row, err := r.store.RelationGet(ctx, db.RelationGetParams{
		User1ID: db.ToUUID(user1ID),
		User2ID: db.ToUUID(user2ID),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceRelation)
	}

	return relationFromRow(row), nil
}

func (r *Repository) GetForUpdate(ctx context.Context, user1ID, user2ID uuid.UUID) (*Relation, error) {
	row, err := r.store.RelationGetForUpdate(ctx, db.RelationGetForUpdateParams{
		User1ID: db.ToUUID(user1ID),
		User2ID: db.ToUUID(user2ID),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceRelation)
	}

	return relationFromRow(row), nil
}

func (r *Repository) ListByUserID(
	ctx context.Context,
	userID uuid.UUID,
	limit int,
) ([]*Relation, error) {
	rows, err := r.store.RelationListByUserID(ctx, db.RelationListByUserIDParams{
		UserID:   db.ToUUID(userID),
		LimitVal: int32(limit),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceRelation)
	}

	return relationsFromListRows(rows), nil
}

func (r *Repository) ListTypeByUserID(
	ctx context.Context,
	userID uuid.UUID,
	relType Type,
	limit int,
) ([]*Relation, error) {
	rows, err := r.store.RelationListTypeByUserID(ctx, db.RelationListTypeByUserIDParams{
		UserID:   db.ToUUID(userID),
		Type:     int16(relType),
		LimitVal: int32(limit),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceRelation)
	}

	return relationsFromTypeRows(rows), nil
}

func (r *Repository) ListFriendsByUserID(
	ctx context.Context,
	userID uuid.UUID,
	limit int,
) ([]*Relation, error) {
	return r.ListTypeByUserID(ctx, userID, TypeFriend, limit)
}

func (r *Repository) CountsByUserID(
	ctx context.Context,
	userID uuid.UUID,
	relType Type,
) (Counts, error) {
	row, err := r.store.RelationCountsByUserID(ctx, db.RelationCountsByUserIDParams{
		UserID: db.ToUUID(userID),
		Type:   int16(relType),
	})
	if err != nil {
		return Counts{}, db.NewError(err, db.ResourceRelation)
	}

	return Counts{
		Total:    int(row.Total),
		Incoming: int(row.Incoming),
		Outgoing: int(row.Outgoing),
	}, nil
}

func (r *Repository) Delete(
	ctx context.Context,
	user1ID,
	user2ID uuid.UUID,
) (int64, error) {
	rowsAffected, err := r.store.RelationDelete(ctx, db.RelationDeleteParams{
		User1ID: db.ToUUID(user1ID),
		User2ID: db.ToUUID(user2ID),
	})
	if err != nil {
		return 0, db.NewError(err, db.ResourceRelation)
	}

	return rowsAffected, nil
}

func (r *Repository) DeleteAllByUserID(ctx context.Context, userID uuid.UUID) (int64, error) {
	rowsAffected, err := r.store.RelationDeleteAllByUserID(ctx, db.ToUUID(userID))
	if err != nil {
		return 0, db.NewError(err, db.ResourceRelation)
	}

	return rowsAffected, nil
}

func relationFromRow(row db.Relation) *Relation {
	return Reconstitute(
		db.FromUUID(row.User1ID),
		db.FromUUID(row.User2ID),
		db.FromUUID(row.ActorID),
		Type(int(row.Type)),
		db.FromTimestamptz(row.Since),
	)
}

func relationsFromListRows(rows []db.RelationListByUserIDRow) []*Relation {
	relations := make([]*Relation, 0, len(rows))
	for _, row := range rows {
		relations = append(relations, Reconstitute(
			db.FromUUID(row.User1ID),
			db.FromUUID(row.User2ID),
			db.FromUUID(row.ActorID),
			Type(int(row.Type)),
			db.FromTimestamptz(row.Since),
		))
	}
	return relations
}

func relationsFromTypeRows(rows []db.RelationListTypeByUserIDRow) []*Relation {
	relations := make([]*Relation, 0, len(rows))
	for _, row := range rows {
		relations = append(relations, Reconstitute(
			db.FromUUID(row.User1ID),
			db.FromUUID(row.User2ID),
			db.FromUUID(row.ActorID),
			Type(int(row.Type)),
			db.FromTimestamptz(row.Since),
		))
	}
	return relations
}
