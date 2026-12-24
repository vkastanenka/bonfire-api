package user

import (
	"bonfire-api/internal/gateway"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

type User struct {
	ID                     uuid.UUID
	Email                  string
	Username               string
	DisplayName            string
	Bio                    *string
	BannerColor            *string
	PreferredPresence      *PreferredPresence
	PreferredPresenceUntil *time.Time
	EmailVerifiedAt        *time.Time
	DisabledAt             *time.Time
	DeleteScheduledAt      *time.Time
	DeletedAt              *time.Time
	UpdatedAt              time.Time
}

type WithPasswordHash struct {
	User         *User
	PasswordHash string
}

func New(
	id uuid.UUID,
	email,
	username,
	displayName string,
	now time.Time,
) *User {
	return &User{
		ID:          id,
		Email:       email,
		Username:    username,
		DisplayName: displayName,
		UpdatedAt:   now.UTC(),
	}
}

func (u *User) EmailIsVerified() bool        { return u.EmailVerifiedAt != nil }
func (u *User) IsDisabled() bool             { return u.DisabledAt != nil }
func (u *User) IsScheduledForDeletion() bool { return u.DeleteScheduledAt != nil }
func (u *User) IsDeleted() bool              { return u.DeletedAt != nil }

func (u *User) EffectivePresence(now time.Time) *PreferredPresence {
	if u.PreferredPresenceUntil != nil && now.After(*u.PreferredPresenceUntil) {
		return nil
	}
	return u.PreferredPresence
}

func (u *User) EnsureActive() error {
	if u.IsDeleted() {
		return ErrUserDeleted()
	}
	if u.IsScheduledForDeletion() {
		return ErrUserScheduledDeletion()
	}
	if u.IsDisabled() {
		return ErrUserDisabled()
	}
	return nil
}

func (u *User) Verify(now time.Time) {
	if u.EmailVerifiedAt == nil {
		nowUTC := now.UTC()
		u.EmailVerifiedAt = &nowUTC
		u.touch(nowUTC)
	}
}

func (u *User) Disable(now time.Time) {
	if u.DisabledAt == nil {
		nowUTC := now.UTC()
		u.DisabledAt = &nowUTC
		u.touch(nowUTC)
	}
}

func (u *User) Enable(now time.Time) {
	if u.DisabledAt != nil {
		u.DisabledAt = nil
		u.touch(now)
	}
}

func (u *User) ScheduleDelete(scheduledAt time.Time, now time.Time) {
	if u.DeleteScheduledAt == nil {
		scheduledUTC := scheduledAt.UTC()
		u.DeletedAt = nil
		u.DeleteScheduledAt = &scheduledUTC
		u.Disable(now)
	}
}

func (u *User) CancelDelete(now time.Time) {
	if u.DeleteScheduledAt != nil {
		u.DeleteScheduledAt = nil
		u.Enable(now)
	}
}

func (u *User) UpdateEmail(newEmail string, now time.Time) {
	if u.Email != newEmail {
		u.Email = newEmail
		u.touch(now)
	}
}

func (u *User) UpdateUsername(newUsername string, now time.Time) {
	if u.Username != newUsername {
		u.Username = newUsername
		u.touch(now)
	}
}

func (u *User) UpdateProfile(displayName string, bio, bannerColor *string, now time.Time) {
	u.DisplayName = displayName
	u.Bio = bio
	u.BannerColor = bannerColor
	u.touch(now)
}

func (u *User) UpdatePreferredPresence(p *gateway.Presence, until *time.Time, now time.Time) {
	u.PreferredPresence = p
	if until != nil {
		t := until.UTC()
		u.PreferredPresenceUntil = &t
	} else {
		u.PreferredPresenceUntil = nil
	}
	u.touch(now)
}

// func (u *User) Anonymize(now time.Time) {
// 	anonID := u.ID.String()
// 	nowUTC := now.UTC()

// 	u.Email = fmt.Sprintf("deleted-%s@deleted.invalid", anonID)
// 	u.Username = fmt.Sprintf("deleted_%s", anonID[:8])
// 	u.DisplayName = "Deleted User"
// 	u.PasswordHash = ""
// 	u.Bio = nil
// 	u.BannerColor = nil
// 	u.PreferredPresence = nil
// 	u.PreferredPresenceUntil = nil
// 	u.EmailVerifiedAt = nil
// 	u.DeleteScheduledAt = nil
// 	u.DeletedAt = &nowUTC
// 	u.DisabledAt = &nowUTC
// 	u.touch(nowUTC)
// }

func (u *User) touch(at time.Time) {
	u.UpdatedAt = at.UTC()
}

func Marshal(u *User) ([]byte, error) {
	return marshalJSON(u, ErrMarshal.WithCause)
}

func Unmarshal(data []byte) (*User, error) {
	return unmarshalJSON[User](data, ErrUnmarshal.WithCause)
}

type DTO struct {
	ID                     uuid.UUID         `json:"id"`
	Email                  string            `json:"email"`
	Username               string            `json:"username"`
	DisplayName            string            `json:"displayName"`
	Bio                    *string           `json:"bio,omitempty"`
	BannerColor            *string           `json:"bannerColor,omitempty"`
	EmailIsVerified        bool              `json:"isVerified"`
	PreferredPresence      *gateway.Presence `json:"preferredPresence,omitempty"`
	PreferredPresenceUntil *time.Time        `json:"preferredPresenceUntil,omitempty"`
	UpdatedAt              time.Time         `json:"updatedAt"`
}

type Public struct {
	ID          uuid.UUID
	Username    string
	DisplayName string
	Bio         *string
	BannerColor *string
	DisabledAt  *time.Time
	UpdatedAt   time.Time
}

func (p *Public) IsDisabled() bool { return p.DisabledAt != nil }

func MarshalPublic(p *Public) ([]byte, error) {
	return marshalJSON(p, ErrPublicMarshal.WithCause)
}

func UnmarshalPublic(data []byte) (*Public, error) {
	return unmarshalJSON[Public](data, ErrPublicUnmarshal.WithCause)
}

type PublicDTO struct {
	ID          uuid.UUID `json:"id"`
	Username    string    `json:"username"`
	DisplayName string    `json:"displayName"`
	Bio         *string   `json:"bio,omitempty"`
	BannerColor *string   `json:"bannerColor,omitempty"`
	IsDisabled  bool      `json:"isDisabled"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

func NewPublicDTO(p *Public) PublicDTO {
	return PublicDTO{
		ID:          p.ID,
		Username:    p.Username,
		DisplayName: p.DisplayName,
		Bio:         p.Bio,
		BannerColor: p.BannerColor,
		IsDisabled:  p.IsDisabled(),
		UpdatedAt:   p.UpdatedAt,
	}
}

func NewPublicDTOs(users []*Public) []PublicDTO {
	out := make([]PublicDTO, len(users))
	for i, p := range users {
		out[i] = NewPublicDTO(p)
	}
	return out
}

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

const passwordResetTTL = time.Hour

type PasswordResetRequest struct {
	UserID    uuid.UUID
	TokenHash [32]byte
	ExpiresAt time.Time
}

func NewPasswordResetRequest(
	userID uuid.UUID,
	tokenHash [32]byte,
	now time.Time,
) *PasswordResetRequest {
	return &PasswordResetRequest{
		UserID:    userID,
		TokenHash: tokenHash,
		ExpiresAt: now.Add(passwordResetTTL).UTC(),
	}
}

const emailUpdateTTL = time.Hour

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

func marshalJSON[T any, E error](v *T, wrap func(error) E) ([]byte, error) {
	if v == nil {
		return nil, nil
	}

	data, err := json.Marshal(v)
	if err != nil {
		return nil, wrap(err)
	}

	return data, nil
}

func unmarshalJSON[T any, E error](data []byte, wrap func(error) E) (*T, error) {
	if len(data) == 0 {
		return nil, nil
	}

	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, wrap(err)
	}

	return &v, nil
}
