package channel

import (
	"bonfire-api/internal/pkg/parse"
)

type ChannelType int

const (
	ChannelTypeUnknown ChannelType = iota
	ChannelTypeDirect
	ChannelTypeGroup
	channelTypeMax
)

var channelTypeNames = [...]string{
	ChannelTypeUnknown: "UNKNOWN",
	ChannelTypeDirect:  "DIRECT",
	ChannelTypeGroup:   "GROUP",
}

func ParseChTypeInt(raw int) (ChannelType, error) {
	return parse.EnumInt(raw, channelTypeMax, "channel type")
}

func ParseChTypeString(s string) (ChannelType, error) {
	return parse.EnumString[ChannelType](s, channelTypeNames[:], "channel type")
}

func (ct ChannelType) IsValid() bool {
	return ct > ChannelTypeUnknown && ct < channelTypeMax
}

func (ct ChannelType) Int() int {
	if ct.IsValid() {
		return int(ct)
	}
	return int(ChannelTypeUnknown)
}

func (ct ChannelType) String() string {
	if ct.IsValid() {
		return channelTypeNames[ct]
	}
	return channelTypeNames[ChannelTypeUnknown]
}

func (ct ChannelType) IsDirect() bool { return ct == ChannelTypeDirect }
func (ct ChannelType) IsGroup() bool  { return ct == ChannelTypeGroup }

func (ct ChannelType) MarshalText() ([]byte, error) {
	return []byte(ct.String()), nil
}

func (ct *ChannelType) UnmarshalText(text []byte) error {
	parsed, err := ParseChTypeString(string(text))
	if err != nil {
		return err
	}
	*ct = parsed
	return nil
}
