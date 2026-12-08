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

type Me struct {
	ID                     uuid.UUID
	Email                  string
	Username               string
	DisplayName            string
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

func ReconstituteMe(
	id uuid.UUID,
	email,
	username,
	displayName string,
	bio,
	bannerColor *string,
	preferredPresence *gateway.Presence,
	preferredPresenceUntil,
	verifiedAt,
	disabledAt,
	deleteScheduledAt,
	deletedAt *time.Time,
	updatedAt time.Time,
) *Me {
	return &Me{
		ID:                     id,
		Email:                  email,
		Username:               username,
		DisplayName:            displayName,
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

func (m *Me) IsVerified() bool             { return m.VerifiedAt != nil }
func (m *Me) IsDisabled() bool             { return m.DisabledAt != nil }
func (m *Me) IsScheduledForDeletion() bool { return m.DeleteScheduledAt != nil }
func (m *Me) IsDeleted() bool              { return m.DeletedAt != nil }

func (m *Me) EffectivePresence(now time.Time) *gateway.Presence {
	if m.PreferredPresenceUntil != nil && now.After(*m.PreferredPresenceUntil) {
		return nil
	}
	return m.PreferredPresence
}

func (m *Me) EnsureActive() error {
	if m.IsDeleted() {
		return ErrUserDeleted()
	}
	if m.IsDisabled() {
		return ErrUserDisabled()
	}
	if m.IsScheduledForDeletion() {
		return ErrUserScheduledDeletion()
	}
	return nil
}

type MeDTO struct {
	ID                     uuid.UUID         `json:"id"`
	Email                  string            `json:"email"`
	Username               string            `json:"username"`
	DisplayName            string            `json:"displayName"`
	Bio                    *string           `json:"bio,omitempty"`
	BannerColor            *string           `json:"bannerColor,omitempty"`
	IsVerified             bool              `json:"isVerified"`
	PreferredPresence      *gateway.Presence `json:"preferredPresence,omitempty"`
	PreferredPresenceUntil *time.Time        `json:"preferredPresenceUntil,omitempty"`
	UpdatedAt              time.Time         `json:"updatedAt"`
}

func NewMeDTO(m *Me) MeDTO {
	return MeDTO{
		ID:                     m.ID,
		Email:                  m.Email,
		Username:               m.Username,
		DisplayName:            m.DisplayName,
		Bio:                    m.Bio,
		BannerColor:            m.BannerColor,
		IsVerified:             m.IsVerified(),
		PreferredPresence:      m.PreferredPresence,
		PreferredPresenceUntil: m.PreferredPresenceUntil,
		UpdatedAt:              m.UpdatedAt,
	}
}

type Public struct {
	ID          uuid.UUID
	Username    string
	DisplayName string
	Bio         *string
	BannerColor *string
	IsDisabled  bool
	UpdatedAt   time.Time
}

func ReconstitutePublic(
	id uuid.UUID,
	username,
	displayName string,
	bio,
	bannerColor *string,
	disabledAt *time.Time,
	updatedAt time.Time,
) *Public {
	return &Public{
		ID:          id,
		Username:    username,
		DisplayName: displayName,
		Bio:         bio,
		BannerColor: bannerColor,
		IsDisabled:  disabledAt != nil,
		UpdatedAt:   updatedAt,
	}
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
		IsDisabled:  p.IsDisabled,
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

type Peer struct {
	User     *Public
	Presence gateway.Presence
}

func NewPeer(u *Public, p gateway.Presence) *Peer {
	if u == nil {
		return nil
	}
	return &Peer{
		User:     u,
		Presence: p,
	}
}

func NewPeers(users []*Public, presences map[uuid.UUID]gateway.Presence) []*Peer {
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

type PeerDTO struct {
	User     PublicDTO        `json:"user"`
	Presence gateway.Presence `json:"presence"`
}

func NewPeerDTO(p *Peer) PeerDTO {
	return PeerDTO{
		User:     NewPublicDTO(p.User),
		Presence: p.Presence,
	}
}

func NewPeerDTOs(peers []*Peer) []PeerDTO {
	out := make([]PeerDTO, len(peers))
	for i, p := range peers {
		out[i] = NewPeerDTO(p)
	}
	return out
}
