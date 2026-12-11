package user

import (
	"time"

	"github.com/google/uuid"
)

type EmailUpdateRequest struct {
	UserID    uuid.UUID
	NewEmail  string
	TokenHash [32]byte
	ExpiresAt time.Time
}
