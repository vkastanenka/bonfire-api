package user

import (
	"time"

	"github.com/google/uuid"
)

type Password struct {
	UserID       uuid.UUID
	PasswordHash string
	UpdatedAt    time.Time
}

func NewPassword(
	userID uuid.UUID,
	passwordHash string,
	now time.Time,
) *Password {
	return &Password{
		UserID:       userID,
		PasswordHash: passwordHash,
		UpdatedAt:    now.UTC(),
	}
}

func (p *Password) UpdateHash(newHash string, now time.Time) {
	if p.PasswordHash != newHash {
		p.PasswordHash = newHash
		p.UpdatedAt = now.UTC()
	}
}

type WithPasswordHash struct {
	User         *User
	PasswordHash string
}
