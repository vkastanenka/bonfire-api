package gateway

import "bonfire-api/internal/parse"

type Presence int

const (
	PresenceUnknown Presence = iota
	PresenceOnline
	PresenceOffline
	PresenceIdle
	PresenceDND
	PresenceInvisible
	presenceMax
)

var presenceNames = [presenceMax]string{
	PresenceUnknown:   "UNKNOWN",
	PresenceOnline:    "ONLINE",
	PresenceOffline:   "OFFLINE",
	PresenceIdle:      "IDLE",
	PresenceDND:       "DND",
	PresenceInvisible: "INVISIBLE",
}

func (p Presence) IsValid() bool   { return p > PresenceUnknown && p < presenceMax }
func (p Presence) IsOffline() bool { return p == PresenceOffline }

func (p Presence) Int() int {
	if p.IsValid() {
		return int(p)
	}
	return int(PresenceUnknown)
}

func (p Presence) String() string {
	if p.IsValid() {
		return presenceNames[p]
	}
	return presenceNames[PresenceUnknown]
}

func (p Presence) Public() Presence {
	if p == PresenceInvisible || !p.IsValid() {
		return PresenceOffline
	}
	return p
}

func (p Presence) MarshalText() ([]byte, error) {
	return []byte(p.String()), nil
}

func (p *Presence) UnmarshalText(text []byte) error {
	parsed, err := ParsePresenceString(string(text))
	if err != nil {
		return err
	}
	*p = parsed
	return nil
}

func ParsePresenceInt(i int) (Presence, error) {
	return parse.EnumInt(i, presenceMax, "presence")
}

func ParsePresenceString(s string) (Presence, error) {
	return parse.EnumString[Presence](s, presenceNames[:], "presence")
}
