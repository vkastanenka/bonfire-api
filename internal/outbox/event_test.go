package outbox

import (
	"bonfire-api/internal/errs"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestNew_BuildsEvent(t *testing.T) {
	t.Parallel()

	ev, err := New("message.created", map[string]int{"id": 7},
		NewOptions{TraceID: "trace-1", MaxAttempts: 3})

	require.NoError(t, err)
	require.Equal(t, "message.created", ev.Type)
	require.NotNil(t, ev.TraceID)
	require.Equal(t, "trace-1", *ev.TraceID)
	require.EqualValues(t, 3, ev.MaxAttempts)
	require.JSONEq(t, `{"id":7}`, string(ev.Payload))
}

func TestNew_OptionsAreOptional(t *testing.T) {
	t.Parallel()

	ev, err := New("message.created", map[string]int{"id": 7})

	require.NoError(t, err)
	require.Nil(t, ev.TraceID)
	require.Equal(t, maxAttemptsDefault, ev.MaxAttempts)
}

func TestNew_TypeValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		typ  string
		ok   bool
	}{
		{"empty", "", false},
		{"spaces", "   ", false},
		{"tabs and newlines", "\t\n", false},
		{"at the limit", strings.Repeat("a", maxTypeLen), true},
		{"over the limit", strings.Repeat("a", maxTypeLen+1), false},
		{"limit counts runes, not bytes", strings.Repeat("é", maxTypeLen), true},
		{"over the limit in runes", strings.Repeat("é", maxTypeLen+1), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := New(tt.typ, map[string]int{"k": 1})
			if tt.ok {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrTypeInvalid)
		})
	}
}

func TestNew_TraceIDValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		trace   string
		want    string // expected stored value when absent is false
		absent  bool   // expect a nil TraceID
		invalid bool   // expect ErrTraceIDInvalid
	}{
		{name: "empty is absent", trace: "", absent: true},
		{name: "spaces are absent", trace: "   ", absent: true},
		{name: "tab is absent", trace: "\t", absent: true},
		{name: "stored as given", trace: " abc ", want: " abc "},
		{name: "at the limit", trace: strings.Repeat("a", maxTraceIDLen), want: strings.Repeat("a", maxTraceIDLen)},
		{name: "over the limit", trace: strings.Repeat("a", maxTraceIDLen+1), invalid: true},
		{name: "limit counts runes, not bytes", trace: strings.Repeat("é", maxTraceIDLen), want: strings.Repeat("é", maxTraceIDLen)},
		{name: "over the limit in runes", trace: strings.Repeat("é", maxTraceIDLen+1), invalid: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ev, err := New("t", map[string]int{"k": 1}, NewOptions{TraceID: tt.trace})

			switch {
			case tt.invalid:
				require.ErrorIs(t, err, ErrTraceIDInvalid)
			case tt.absent:
				require.NoError(t, err)
				require.Nil(t, ev.TraceID)
			default:
				require.NoError(t, err)
				require.NotNil(t, ev.TraceID)
				require.Equal(t, tt.want, *ev.TraceID)
			}
		})
	}
}

func TestNew_MaxAttemptsValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   int32
		want int32
		ok   bool
	}{
		{"zero takes the default", 0, maxAttemptsDefault, true},
		{"one", 1, 1, true},
		{"at the limit", maxAttemptsLimit, maxAttemptsLimit, true},
		{"over the limit", maxAttemptsLimit + 1, 0, false},
		{"negative", -1, 0, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ev, err := New("t", map[string]int{"k": 1}, NewOptions{MaxAttempts: tt.in})
			if !tt.ok {
				require.ErrorIs(t, err, ErrMaxAttemptsInvalid)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, ev.MaxAttempts)
		})
	}
}

func TestNew_RejectsEmptyPayloads(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		data any
	}{
		{"empty struct", struct{}{}},
		{"empty map", map[string]int{}},
		{"empty slice", []int{}},
		{"nil slice", []int(nil)},
		{"nil", nil},
		{"nil pointer", (*int)(nil)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := New("t", tt.data)
			require.ErrorIs(t, err, ErrPayloadEmpty)
		})
	}
}

func TestNew_RejectsUnmarshalablePayload(t *testing.T) {
	t.Parallel()

	_, err := New("t", make(chan int))

	require.ErrorIs(t, err, ErrPayloadMarshalFailed)

	var unsupported *json.UnsupportedTypeError
	require.ErrorAs(t, err, &unsupported, "the marshal failure must be kept as the cause")
}

func TestNew_PayloadSizeLimit(t *testing.T) {
	t.Parallel()

	// A JSON string adds two quote characters around its content.
	atLimit, err := New("t", strings.Repeat("a", maxPayloadBytes-2))
	require.NoError(t, err)
	require.Len(t, atLimit.Payload, maxPayloadBytes)

	_, err = New("t", strings.Repeat("a", maxPayloadBytes-1))
	require.ErrorIs(t, err, ErrPayloadTooLarge)
}

func TestFormatLastError_Nil(t *testing.T) {
	t.Parallel()
	require.Nil(t, formatLastError(nil))
}

func TestFormatLastError_Sanitizes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "boom", "boom"},
		{"empty", "", "unknown error"},
		{"blank", " \t\n", "unknown error"},
		{"only NUL bytes", "\x00\x00", "unknown error"},
		{"NUL bytes removed", "a\x00b", "ab"},
		{"invalid UTF-8 replaced", "a\xffb", "a\uFFFDb"},
		{"unicode kept", "échec ✗", "échec ✗"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := formatLastError(errors.New(tt.in))
			require.NotNil(t, got)
			require.Equal(t, tt.want, *got)
		})
	}
}

func TestFormatLastError_Truncates(t *testing.T) {
	t.Parallel()

	atLimit := strings.Repeat("a", maxLastErrorLen)
	got := formatLastError(errors.New(atLimit))
	require.Equal(t, atLimit, *got, "a message exactly at the limit is untouched")

	got = formatLastError(errors.New(strings.Repeat("a", maxLastErrorLen+1)))
	require.Equal(t, strings.Repeat("a", maxLastErrorLen-3)+"...", *got)

	// Multi-byte characters must be cut on a rune boundary.
	got = formatLastError(errors.New(strings.Repeat("é", maxLastErrorLen+10)))
	require.True(t, utf8.ValidString(*got))
	require.Equal(t, maxLastErrorLen, utf8.RuneCountInString(*got))
	require.True(t, strings.HasSuffix(*got, "..."))
}

func TestSentinelErrors_HaveDistinctIdentities(t *testing.T) {
	t.Parallel()

	all := []*errs.Error{
		ErrTypeInvalid,
		ErrTraceIDInvalid,
		ErrMaxAttemptsInvalid,
		ErrPayloadMarshalFailed,
		ErrPayloadEmpty,
		ErrPayloadTooLarge,
	}

	seen := make(map[string]bool, len(all))
	for _, e := range all {
		key := e.Code().String() + "/" + e.Reason()
		require.False(t, seen[key], "duplicate sentinel identity %s", key)
		seen[key] = true
	}
}
