package user

import (
	"time"

	"github.com/google/uuid"
)

const emailUpdateTTL = 10 * time.Minute

type EmailUpdateRequest struct {
	UserID    uuid.UUID
	NewEmail  string
	TokenHash [32]byte
	ExpiresAt time.Time
}

func NewEmailUpdateRequest(
	userID uuid.UUID,
	newEmail string,
	tokenHash [32]byte,
	now time.Time,
) *EmailUpdateRequest {
	return &EmailUpdateRequest{
		UserID:    userID,
		NewEmail:  newEmail,
		TokenHash: tokenHash,
		ExpiresAt: now.Add(emailUpdateTTL).UTC(),
	}
}
