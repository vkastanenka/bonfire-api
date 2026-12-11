package duration

import (
	"bonfire-api/internal/errs"
	"bonfire-api/internal/pkg/parse"
	"time"
)

type Duration int

const (
	DurationUnknown Duration = 0
	Duration15Min   Duration = 1
	Duration1Hour   Duration = 2
	Duration8Hours  Duration = 3
	Duration24Hours Duration = 4
	Duration3Days   Duration = 5
	DurationForever Duration = 6
)

var muteDurationNames = [...]string{
	DurationUnknown: "UNKNOWN",
	Duration15Min:   "15_MIN",
	Duration1Hour:   "1_HOUR",
	Duration8Hours:  "8_HOURS",
	Duration24Hours: "24_HOURS",
	Duration3Days:   "3_DAYS",
	DurationForever: "FOREVER",
}

func ParseDurationInt(raw int) (Duration, error) {
	return parse.EnumInt(raw, muteDurationMax, "mute_duration")
}

func ParseDurationString(s string) (Duration, error) {
	return parse.EnumString[Duration](s, muteDurationNames[:], "mute_duration")
}

func (m Duration) IsValid() bool {
	return m > DurationUnknown && m < muteDurationMax
}

func (m Duration) Int() int {
	if m.IsValid() {
		return int(m)
	}
	return int(DurationUnknown)
}

func (m Duration) String() string {
	if uint(m) < uint(len(muteDurationNames)) {
		return muteDurationNames[m]
	}
	return muteDurationNames[DurationUnknown]
}

func (m Duration) Is15Min() bool   { return m == Duration15Min }
func (m Duration) Is1Hour() bool   { return m == Duration1Hour }
func (m Duration) Is8Hours() bool  { return m == Duration8Hours }
func (m Duration) Is24Hours() bool { return m == Duration24Hours }
func (m Duration) Is3Days() bool   { return m == Duration3Days }
func (m Duration) IsForever() bool { return m == DurationForever }

func (m Duration) ToDuration() (time.Duration, bool) {
	switch m {
	case Duration15Min:
		return 15 * time.Minute, true
	case Duration1Hour:
		return time.Hour, true
	case Duration8Hours:
		return 8 * time.Hour, true
	case Duration24Hours:
		return 24 * time.Hour, true
	case Duration3Days:
		return 72 * time.Hour, true
	case DurationForever:
		return 0, true
	default:
		return 0, false
	}
}

var MuteForeverUntil = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)

func (m Duration) CalculateUntil(now time.Time) (*time.Time, error) {
	if !m.IsValid() {
		return nil, errs.Internal("Cannot calculate expiry for invalid duration.").
			Meta("enum", "channel_mute_duration")
	}
	if m.IsForever() {
		until := MuteForeverUntil
		return &until, nil
	}

	dur, _ := m.ToDuration()
	until := now.Add(dur)
	return &until, nil
}

func (m Duration) MarshalText() ([]byte, error) {
	return []byte(m.String()), nil
}

func (m *Duration) UnmarshalText(text []byte) error {
	parsed, err := ParseDurationString(string(text))
	if err != nil {
		return err
	}
	*m = parsed
	return nil
}
