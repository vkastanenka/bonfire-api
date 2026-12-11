package user

import (
	"bonfire-api/internal/gateway"
	"errors"
	"fmt"
)

var (
	ErrInvalidPreferredPresence = errors.New("user: invalid preferred presence")
)

type PreferredPresence int

const (
	PreferredPresenceUnknown   PreferredPresence = PreferredPresence(gateway.PresenceUnknown)
	PreferredPresenceIdle      PreferredPresence = PreferredPresence(gateway.PresenceIdle)
	PreferredPresenceDND       PreferredPresence = PreferredPresence(gateway.PresenceDND)
	PreferredPresenceInvisible PreferredPresence = PreferredPresence(gateway.PresenceInvisible)
)

func (p PreferredPresence) String() string {
	if !p.IsValid() {
		return gateway.PresenceUnknown.String()
	}
	return gateway.Presence(p).String()
}

func (p PreferredPresence) IsValid() bool {
	switch p {
	case PreferredPresenceUnknown, PreferredPresenceIdle,
		PreferredPresenceDND, PreferredPresenceInvisible:
		return true
	}
	return false
}

func (p PreferredPresence) MarshalText() ([]byte, error) {
	return []byte(p.String()), nil
}

func (p *PreferredPresence) UnmarshalText(text []byte) error {
	var v gateway.Presence
	if string(text) != gateway.PresenceUnknown.String() {
		if err := v.UnmarshalText(text); err != nil {
			return err
		}
	}
	parsed := PreferredPresence(v)
	if !parsed.IsValid() {
		return fmt.Errorf("%w: %q", ErrInvalidPreferredPresence, text)
	}
	*p = parsed
	return nil
}
