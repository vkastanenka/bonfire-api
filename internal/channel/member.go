package channel

import (
	"bonfire-api/internal/pkg/errs"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

const (
	MaxMemberships = 100
)

type Member struct {
	ChannelID         uuid.UUID
	UserID            uuid.UUID
	LastReadMessageID *uuid.UUID
	PinnedAt          *time.Time
	MutedUntil        *time.Time
	UnreadCount       int
	IsVisible         bool
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

func NewMember(
	channelID uuid.UUID,
	userID uuid.UUID,
	unreadCount int,
	now time.Time,
) *Member {
	nowUTC := now.UTC()
	return &Member{
		ChannelID:   channelID,
		UserID:      userID,
		UnreadCount: unreadCount,
		IsVisible:   true,
		CreatedAt:   nowUTC,
		UpdatedAt:   nowUTC,
	}
}

func NewCreatorMember(
	channelID uuid.UUID,
	userID uuid.UUID,
	now time.Time,
) *Member {
	return NewMember(channelID, userID, 0, now)
}

func NewPeerMember(
	channelID uuid.UUID,
	userID uuid.UUID,
	now time.Time,
) *Member {
	return NewMember(channelID, userID, 1, now)
}

func NewPeerMembers(
	channelID uuid.UUID,
	userIDs []uuid.UUID,
	now time.Time,
) []*Member {
	peers := make([]*Member, 0, len(userIDs))
	for _, userID := range userIDs {
		peers = append(peers, NewPeerMember(channelID, userID, now))
	}
	return peers
}

func NewMembers(
	channelID uuid.UUID,
	creatorID uuid.UUID,
	peerIDs []uuid.UUID,
	now time.Time,
) []*Member {
	members := make([]*Member, 0, len(peerIDs)+1)
	members = append(members, NewCreatorMember(channelID, creatorID, now))

	for _, peerID := range peerIDs {
		members = append(members, NewPeerMember(channelID, peerID, now))
	}

	return members
}

func ReconstituteMember(
	channelID uuid.UUID,
	userID uuid.UUID,
	lastReadMessageID *uuid.UUID,
	pinnedAt *time.Time,
	mutedUntil *time.Time,
	unreadCount int,
	isVisible bool,
	createdAt time.Time,
	updatedAt time.Time,
) *Member {
	return &Member{
		ChannelID:         channelID,
		UserID:            userID,
		LastReadMessageID: lastReadMessageID,
		PinnedAt:          pinnedAt,
		MutedUntil:        mutedUntil,
		UnreadCount:       unreadCount,
		IsVisible:         isVisible,
		CreatedAt:         createdAt,
		UpdatedAt:         updatedAt,
	}
}

func (m *Member) IsPinned() bool { return m.PinnedAt != nil }

func (m *Member) IsMuted(now time.Time) bool {
	if m.MutedUntil == nil {
		return false
	}
	return now.UTC().Before(*m.MutedUntil)
}

func (m *Member) Pin(now time.Time) {
	nowUTC := now.UTC()
	m.PinnedAt = &nowUTC
	m.touch(nowUTC)
}

func (m *Member) Unpin(now time.Time) {
	m.PinnedAt = nil
	m.touch(now)
}

func (m *Member) Mute(until *time.Time, now time.Time) {
	if until != nil {
		untilUTC := until.UTC()
		m.MutedUntil = &untilUTC
	} else {
		m.MutedUntil = nil
	}
	m.touch(now)
}

func (m *Member) SetVisible(visible bool, now time.Time) {
	m.IsVisible = visible
	m.touch(now)
}

func (m *Member) MarkRead(messageID *uuid.UUID, at time.Time) {
	atUTC := at.UTC()
	m.LastReadMessageID = messageID
	m.UnreadCount = 0
	m.touch(atUTC)
}

func (m *Member) IncrementUnread(amount int, now time.Time) {
	m.UnreadCount += amount
	m.IsVisible = true
	m.touch(now)
}

func (m *Member) touch(at time.Time) {
	m.UpdatedAt = at.UTC()
}

func UnmarshalMember(data []byte) (*Member, error) {
	if len(data) == 0 {
		return nil, nil
	}

	var m Member
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}

	return &m, nil
}

func MarshalMember(m *Member) ([]byte, error) {
	if m == nil {
		return nil, nil
	}

	bytes, err := json.Marshal(m)
	if err != nil {
		return nil, errs.Internal("Failed to marshal channel member json.").Wrap(err)
	}

	return bytes, nil
}

type MemberDTO struct {
	ChannelID         uuid.UUID  `json:"channelId"`
	UserID            uuid.UUID  `json:"userId"`
	LastReadMessageID *uuid.UUID `json:"lastReadMessageId,omitempty"`
	MutedUntil        *time.Time `json:"mutedUntil,omitempty"`
	PinnedAt          *time.Time `json:"pinnedAt,omitempty"`
	UnreadCount       int        `json:"unreadCount"`
	IsVisible         bool       `json:"isVisible"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
}

func NewMemberDTO(m *Member) MemberDTO {
	return MemberDTO{
		ChannelID:         m.ChannelID,
		UserID:            m.UserID,
		LastReadMessageID: m.LastReadMessageID,
		MutedUntil:        m.MutedUntil,
		PinnedAt:          m.PinnedAt,
		UnreadCount:       m.UnreadCount,
		IsVisible:         m.IsVisible,
		CreatedAt:         m.CreatedAt,
		UpdatedAt:         m.UpdatedAt,
	}
}

func NewMemberDTOs(members []*Member) []MemberDTO {
	dtos := make([]MemberDTO, len(members))
	for i, m := range members {
		dtos[i] = NewMemberDTO(m)
	}
	return dtos
}

type Membership struct {
	Channel *Channel
	Member  *Member
	PeerIDs []uuid.UUID
}

type MembershipDTO struct {
	Channel ChannelDTO  `json:"channel"`
	Member  MemberDTO   `json:"member"`
	PeerIDs []uuid.UUID `json:"peerIds"`
}

func NewMembershipDTO(m *Membership) MembershipDTO {
	peerIDs := m.PeerIDs
	if peerIDs == nil {
		peerIDs = []uuid.UUID{}
	}

	return MembershipDTO{
		Channel: NewDTO(m.Channel),
		Member:  NewMemberDTO(m.Member),
		PeerIDs: peerIDs,
	}
}

func NewMembershipDTOs(memberships []*Membership) []MembershipDTO {
	dtos := make([]MembershipDTO, len(memberships))
	for i, m := range memberships {
		dtos[i] = NewMembershipDTO(m)
	}
	return dtos
}
