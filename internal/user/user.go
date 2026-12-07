package user

import (
	"bonfire-api/internal/gateway"
	"fmt"
	"time"

	"github.com/google/uuid"
)

type User struct {
	ID                     uuid.UUID
	Email                  string
	Username               string
	DisplayName            string
	PasswordHash           string
	Bio                    *string
	BannerColor            *string
	PreferredPresence      *gateway.Presence
	PreferredPresenceUntil *time.Time
	VerifiedAt             *time.Time
	DisabledAt             *time.Time
	DeleteScheduledAt      *time.Time
	DeletedAt              *time.Time
	UpdatedAt              time.Time
}

func New(
	id uuid.UUID,
	email,
	username,
	displayName,
	passwordHash string,
	now time.Time,
) *User {
	return &User{
		ID:           id,
		Email:        email,
		Username:     username,
		DisplayName:  displayName,
		PasswordHash: passwordHash,
		UpdatedAt:    now.UTC(),
	}
}

func Reconstitute(
	id uuid.UUID,
	email,
	username,
	displayName,
	passwordHash string,
	bio,
	bannerColor *string,
	preferredPresence *gateway.Presence,
	preferredPresenceUntil,
	verifiedAt,
	disabledAt,
	deleteScheduledAt,
	deletedAt *time.Time,
	updatedAt time.Time,
) *User {
	return &User{
		ID:                     id,
		Email:                  email,
		Username:               username,
		DisplayName:            displayName,
		PasswordHash:           passwordHash,
		Bio:                    bio,
		BannerColor:            bannerColor,
		PreferredPresence:      preferredPresence,
		PreferredPresenceUntil: preferredPresenceUntil,
		VerifiedAt:             verifiedAt,
		DisabledAt:             disabledAt,
		DeleteScheduledAt:      deleteScheduledAt,
		DeletedAt:              deletedAt,
		UpdatedAt:              updatedAt,
	}
}

func (u *User) IsVerified() bool             { return u.VerifiedAt != nil }
func (u *User) IsDisabled() bool             { return u.DisabledAt != nil }
func (u *User) IsScheduledForDeletion() bool { return u.DeleteScheduledAt != nil }
func (u *User) IsDeleted() bool              { return u.DeletedAt != nil }

func (u *User) EffectivePresence(now time.Time) *gateway.Presence {
	if u.PreferredPresenceUntil != nil && now.After(*u.PreferredPresenceUntil) {
		return nil
	}
	return u.PreferredPresence
}

func (u *User) EnsureActive() error {
	if u.IsDeleted() {
		return ErrUserDeleted()
	}
	if u.IsDisabled() {
		return ErrUserDisabled()
	}
	if u.IsScheduledForDeletion() {
		return ErrUserScheduledDeletion()
	}
	return nil
}

func (u *User) Verify(now time.Time) {
	if u.VerifiedAt == nil {
		nowUTC := now.UTC()
		u.VerifiedAt = &nowUTC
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

func (u *User) UpdatePasswordHash(newHash string, now time.Time) {
	u.PasswordHash = newHash
	u.touch(now)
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

func (u *User) Anonymize(now time.Time) {
	anonID := u.ID.String()
	nowUTC := now.UTC()

	u.Email = fmt.Sprintf("deleted-%s@deleted.invalid", anonID)
	u.Username = fmt.Sprintf("deleted_%s", anonID[:8])
	u.DisplayName = "Deleted User"
	u.PasswordHash = ""
	u.Bio = nil
	u.BannerColor = nil
	u.PreferredPresence = nil
	u.PreferredPresenceUntil = nil
	u.VerifiedAt = nil
	u.DeleteScheduledAt = nil
	u.DeletedAt = &nowUTC
	u.DisabledAt = &nowUTC
	u.touch(nowUTC)
}

func (u *User) touch(at time.Time) {
	u.UpdatedAt = at.UTC()
}

type Peer struct {
	User     *User
	Presence gateway.Presence
}

func NewPeer(u *User, p gateway.Presence) *Peer {
	if u == nil {
		return nil
	}
	return &Peer{
		User:     u,
		Presence: p,
	}
}

func NewPeers(users []*User, presences map[uuid.UUID]gateway.Presence) []*Peer {
	if len(users) == 0 {
		return nil
	}

	peers := make([]*Peer, 0, len(users))
	for _, u := range users {
		if u == nil {
			continue
		}
		peers = append(peers, NewPeer(u, presences[u.ID]))
	}

	if len(peers) == 0 {
		return nil
	}

	return peers
}

type DTO struct {
	ID                     uuid.UUID         `json:"id"`
	Username               string            `json:"username"`
	DisplayName            string            `json:"displayName"`
	Bio                    *string           `json:"bio,omitempty"`
	BannerColor            *string           `json:"bannerColor,omitempty"`
	PreferredPresence      *gateway.Presence `json:"preferredPresence,omitempty"`
	PreferredPresenceUntil *time.Time        `json:"preferredPresenceUntil,omitempty"`
	IsDisabled             bool              `json:"isDisabled"`
	UpdatedAt              time.Time         `json:"updatedAt"`
}

func NewDTO(u *User) *DTO {
	if u == nil {
		return nil
	}
	return &DTO{
		ID:                     u.ID,
		Username:               u.Username,
		DisplayName:            u.DisplayName,
		Bio:                    u.Bio,
		BannerColor:            u.BannerColor,
		PreferredPresence:      u.PreferredPresence,
		PreferredPresenceUntil: u.PreferredPresenceUntil,
		IsDisabled:             u.IsDisabled(),
		UpdatedAt:              u.UpdatedAt,
	}
}

func NewDTOs(users []*User) []DTO {
	if len(users) == 0 {
		return nil
	}

	dtos := make([]DTO, 0, len(users))
	for _, u := range users {
		if dto := NewDTO(u); dto != nil {
			dtos = append(dtos, *dto)
		}
	}

	return dtos
}

func NewDTOsMap(users map[uuid.UUID]*User) map[uuid.UUID]*DTO {
	dtos := make(map[uuid.UUID]*DTO, len(users))
	for id, u := range users {
		if dto := NewDTO(u); dto != nil {
			dtos[id] = dto
		}
	}

	return dtos
}

type MeDTO struct {
	ID                     uuid.UUID         `json:"id"`
	Email                  string            `json:"email"`
	Username               string            `json:"username"`
	DisplayName            string            `json:"displayName"`
	Bio                    *string           `json:"bio,omitempty"`
	BannerColor            *string           `json:"bannerColor,omitempty"`
	IsVerified             bool              `json:"isVerified"`
	VerifiedAt             *time.Time        `json:"verifiedAt,omitempty"`
	PreferredPresence      *gateway.Presence `json:"preferredPresence,omitempty"`
	PreferredPresenceUntil *time.Time        `json:"preferredPresenceUntil,omitempty"`
	UpdatedAt              time.Time         `json:"updatedAt"`
}

func NewMeDTO(u *User) *MeDTO {
	if u == nil {
		return nil
	}
	return &MeDTO{
		ID:                     u.ID,
		Email:                  u.Email,
		Username:               u.Username,
		DisplayName:            u.DisplayName,
		Bio:                    u.Bio,
		BannerColor:            u.BannerColor,
		IsVerified:             u.IsVerified(),
		VerifiedAt:             u.VerifiedAt,
		PreferredPresence:      u.PreferredPresence,
		PreferredPresenceUntil: u.PreferredPresenceUntil,
		UpdatedAt:              u.UpdatedAt,
	}
}
