package channel

import (
	"time"

	"github.com/google/uuid"
)

const (
	MessageMemberHidden                 = "member.hidden"
	MessageMemberLastReadMessageUpdated = "member.last_read_message_updated"
	MessageMemberPinnedAtUpdated        = "member.pinned_at_updated"
	MessageMemberMutedUntilUpdated      = "member.muted_until_updated"
)

type MessageMemberHiddenPayload struct {
	ChannelID string `json:"channelId"`
}

func newMessageMemberHiddenPayload(channelID uuid.UUID) MessageMemberHiddenPayload {
	return MessageMemberHiddenPayload{
		ChannelID: channelID.String(),
	}
}

type MessageMemberLastReadMessageUpdatedPayload struct {
	ChannelID         string `json:"channelId"`
	LastReadMessageID string `json:"lastReadMessageId"`
	LastReadMessageAt string `json:"lastReadMessageAt"`
	MentionCount      int    `json:"mentionCount"`
	UpdatedAt         string `json:"updatedAt"`
}

func newMessageMemberLastReadMessageUpdatedPayload(
	channelID uuid.UUID,
	lastReadMessageID uuid.UUID,
	lastReadMessageAt time.Time,
	mentionCount int,
	updatedAt time.Time,
) MessageMemberLastReadMessageUpdatedPayload {
	return MessageMemberLastReadMessageUpdatedPayload{
		ChannelID:         channelID.String(),
		LastReadMessageID: lastReadMessageID.String(),
		LastReadMessageAt: formatTime(lastReadMessageAt),
		MentionCount:      mentionCount,
		UpdatedAt:         formatTime(updatedAt),
	}
}

type MessageMemberPinnedAtUpdatedPayload struct {
	ChannelID string  `json:"channelId"`
	PinnedAt  *string `json:"pinnedAt,omitempty"`
	UpdatedAt string  `json:"updatedAt"`
}

func newMessageMemberPinnedAtUpdatedPayload(
	channelID uuid.UUID,
	pinnedAt *time.Time,
	updatedAt time.Time,
) MessageMemberPinnedAtUpdatedPayload {
	return MessageMemberPinnedAtUpdatedPayload{
		ChannelID: channelID.String(),
		PinnedAt:  formatTimePtr(pinnedAt),
		UpdatedAt: formatTime(updatedAt),
	}
}

type MessageMemberMutedUntilUpdatedPayload struct {
	ChannelID  string  `json:"channelId"`
	MutedUntil *string `json:"mutedUntil,omitempty"`
	UpdatedAt  string  `json:"updatedAt"`
}

func newMessageMemberMutedUntilUpdatedPayload(
	channelID uuid.UUID,
	mutedUntil *time.Time,
	updatedAt time.Time,
) MessageMemberMutedUntilUpdatedPayload {
	return MessageMemberMutedUntilUpdatedPayload{
		ChannelID:  channelID.String(),
		MutedUntil: formatTimePtr(mutedUntil),
		UpdatedAt:  formatTime(updatedAt),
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
