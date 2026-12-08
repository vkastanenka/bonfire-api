package channel

import (
	"bonfire-api/internal/pkg/errs"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

const (
	ChannelMaxSidebarItems = 100
)

type Channel struct {
	ID            uuid.UUID
	LastMessageID *uuid.UUID
	UpdatedAt     time.Time
}

func New(id uuid.UUID, now time.Time) *Channel {
	return &Channel{
		ID:        id,
		UpdatedAt: now.UTC(),
	}
}

func Reconstitute(
	id uuid.UUID,
	lastMessageID *uuid.UUID,
	updatedAt time.Time,
) *Channel {
	return &Channel{
		ID:            id,
		LastMessageID: lastMessageID,
		UpdatedAt:     updatedAt,
	}
}

func (c *Channel) RecordMessage(messageID uuid.UUID, at time.Time) {
	atUTC := at.UTC()
	c.LastMessageID = &messageID
	c.touch(atUTC)
}

func (c *Channel) touch(at time.Time) {
	c.UpdatedAt = at.UTC()
}

func UnmarshalChannel(data []byte) (*Channel, error) {
	if len(data) == 0 {
		return nil, nil
	}

	var ch Channel
	if err := json.Unmarshal(data, &ch); err != nil {
		return nil, err
	}

	return &ch, nil
}

func MarshalChannel(ch *Channel) ([]byte, error) {
	if ch == nil {
		return nil, nil
	}

	bytes, err := json.Marshal(ch)
	if err != nil {
		return nil, errs.Internal("Failed to marshal channel json.").Wrap(err)
	}

	return bytes, nil
}

type ChannelDTO struct {
	ID            uuid.UUID  `json:"id"`
	LastMessageID *uuid.UUID `json:"lastMessageId,omitempty"`
	UpdatedAt     time.Time  `json:"updatedAt"`
}

func NewDTO(c *Channel) ChannelDTO {
	return ChannelDTO{
		ID:            c.ID,
		LastMessageID: c.LastMessageID,
		UpdatedAt:     c.UpdatedAt,
	}
}

func NewDTOs(channels []*Channel) []ChannelDTO {
	dtos := make([]ChannelDTO, len(channels))
	for i, c := range channels {
		dtos[i] = NewDTO(c)
	}
	return dtos
}
