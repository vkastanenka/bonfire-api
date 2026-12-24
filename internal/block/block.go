package block

import (
	"time"

	"github.com/google/uuid"
)

const (
	MaxOutgoingBlocks = 1000
)

type UserBlock struct {
	BlockerID uuid.UUID
	BlockedID uuid.UUID
	CreatedAt time.Time
}

func New(
	blockerID,
	blockedID uuid.UUID,
	createdAt time.Time,
) *UserBlock {
	return &UserBlock{
		BlockerID: blockerID,
		BlockedID: blockedID,
		CreatedAt: createdAt.UTC(),
	}
}

func Reconstitute(
	blockerID,
	blockedID uuid.UUID,
	createdAt time.Time,
) *UserBlock {
	return &UserBlock{
		BlockerID: blockerID,
		BlockedID: blockedID,
		CreatedAt: createdAt.UTC(),
	}
}

func (r *UserBlock) IsBlocker(userID uuid.UUID) bool {
	return r.BlockerID == userID
}

func (r *UserBlock) IsBlocked(userID uuid.UUID) bool {
	return r.BlockedID == userID
}
