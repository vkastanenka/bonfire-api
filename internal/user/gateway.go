package user

import (
	"time"

	"github.com/google/uuid"
)

const (
	messageEmailUpdated             = "user.email_updated.v1"
	messageUsernameUpdated          = "user.username_updated.v1"
	messagePasswordUpdated          = "user.password_updated.v1"
	messagePreferredPresenceUpdated = "user.preferred_presence_updated.v1"
	messageProfileUpdated           = "user.profile_updated.v1"
	messageDisabled                 = "user.disabled.v1"
)

type messageEmailUpdatedPayload struct {
	UserID    string `json:"userId"`
	Email     string `json:"email"`
	UpdatedAt string `json:"updatedAt"`
}

func newMessageEmailUpdatedPayload(userID uuid.UUID, email string, updatedAt time.Time) messageEmailUpdatedPayload {
	return messageEmailUpdatedPayload{
		UserID:    userID.String(),
		Email:     email,
		UpdatedAt: formatTime(updatedAt),
	}
}

type messageUsernameUpdatedPayload struct {
	UserID    string `json:"userId"`
	Username  string `json:"username"`
	UpdatedAt string `json:"updatedAt"`
}

func newMessageUsernameUpdatedPayload(userID uuid.UUID, username string, updatedAt time.Time) messageUsernameUpdatedPayload {
	return messageUsernameUpdatedPayload{
		UserID:    userID.String(),
		Username:  username,
		UpdatedAt: formatTime(updatedAt),
	}
}

type messagePasswordUpdatedPayload struct {
	UserID    string `json:"userId"`
	UpdatedAt string `json:"updatedAt"`
}

func newMessagePasswordUpdatedPayload(userID uuid.UUID, updatedAt time.Time) messagePasswordUpdatedPayload {
	return messagePasswordUpdatedPayload{
		UserID:    userID.String(),
		UpdatedAt: formatTime(updatedAt),
	}
}

type messagePreferredPresenceUpdatedPayload struct {
	UserID    string  `json:"userId"`
	Presence  *string `json:"presence"`
	Until     *string `json:"until"`
	UpdatedAt string  `json:"updatedAt"`
}

func newMessagePreferredPresenceUpdatedPayload(
	userID uuid.UUID,
	presence *PreferredPresence,
	until *time.Time,
	updatedAt time.Time,
) messagePreferredPresenceUpdatedPayload {
	var presenceStr *string
	if presence != nil {
		s := presence.String()
		presenceStr = &s
	}

	return messagePreferredPresenceUpdatedPayload{
		UserID:    userID.String(),
		Presence:  presenceStr,
		Until:     formatTimePtr(until),
		UpdatedAt: formatTime(updatedAt),
	}
}

type messageProfileUpdatedPayload struct {
	UserID      string  `json:"userId"`
	DisplayName string  `json:"displayName"`
	Bio         *string `json:"bio"`
	BannerColor *string `json:"bannerColor"`
	UpdatedAt   string  `json:"updatedAt"`
}

func newMessageProfileUpdatedPayload(userID uuid.UUID, displayName string, bio, bannerColor *string, updatedAt time.Time) messageProfileUpdatedPayload {
	return messageProfileUpdatedPayload{
		UserID:      userID.String(),
		DisplayName: displayName,
		Bio:         bio,
		BannerColor: bannerColor,
		UpdatedAt:   formatTime(updatedAt),
	}
}

type messageDisabledPayload struct {
	UserID    string `json:"userId"`
	UpdatedAt string `json:"updatedAt"`
}

func newMessageDisabledPayload(userID uuid.UUID, updatedAt time.Time) messageDisabledPayload {
	return messageDisabledPayload{
		UserID:    userID.String(),
		UpdatedAt: formatTime(updatedAt),
	}
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func formatTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := formatTime(*t)
	return &s
}
