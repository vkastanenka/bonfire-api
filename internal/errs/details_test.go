package errs

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"
)

func TestDetailTypeURL(t *testing.T) {
	tests := []struct {
		name      string
		detail    Detail
		nilDetail Detail
		want      string
	}{
		{"ErrorInfo", NewErrorInfo("SOME_REASON", "", nil), (*ErrorInfo)(nil), DetailErrorInfo},
		{"RetryInfo", NewRetryInfo(time.Second), (*RetryInfo)(nil), DetailRetryInfo},
		{"DebugInfo", NewDebugInfo("boom"), (*DebugInfo)(nil), DetailDebugInfo},
		{"BadRequest", NewBadRequest(FieldViolation{Field: "f"}), (*BadRequest)(nil), DetailBadRequest},
		{"RequestInfo", NewRequestInfo("req-1", ""), (*RequestInfo)(nil), DetailRequestInfo},
		{"ResourceInfo", NewResourceInfo("user", "1", "", ""), (*ResourceInfo)(nil), DetailResourceInfo},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.detail.TypeURL(); got != tt.want {
				t.Errorf("TypeURL() = %q, want %q", got, tt.want)
			}
			if got := tt.nilDetail.TypeURL(); got != "" {
				t.Errorf("nil TypeURL() = %q, want empty", got)
			}
		})
	}
}

func TestNewErrorInfoReason(t *testing.T) {
	longest := strings.Repeat("A", errorInfoReasonMaxLength)

	tests := []struct {
		name   string
		reason string
		valid  bool
	}{
		{"simple", "USER_NOT_FOUND", true},
		{"digits", "ERROR_42", true},
		{"minimum length", "ABC", true},
		{"maximum length", longest, true},
		{"empty", "", false},
		{"too short", "AB", false},
		{"too long", longest + "A", false},
		{"lowercase", "user_not_found", false},
		{"leading digit", "1ERROR", false},
		{"leading underscore", "_ERROR", false},
		{"trailing underscore", "ERROR_", false},
		{"hyphen", "USER-NOT-FOUND", false},
		{"space", "USER NOT FOUND", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := tt.reason
			if !tt.valid {
				want = "INTERNAL"
			}
			if got := NewErrorInfo(tt.reason, "", nil).Reason; got != want {
				t.Errorf("Reason = %q, want %q", got, want)
			}
		})
	}
}

func TestNewErrorInfoDomain(t *testing.T) {
	if got := NewErrorInfo("ABC", "", nil).Domain; got != getDomain() {
		t.Errorf("Domain = %q, want configured domain %q", got, getDomain())
	}
	if got := NewErrorInfo("ABC", "other.test", nil).Domain; got != "other.test" {
		t.Errorf("Domain = %q, want other.test", got)
	}
}

func TestNewErrorInfoMetadata(t *testing.T) {
	longest := "k" + strings.Repeat("a", errorInfoMetaKeyMaxLength-1)

	tests := []struct {
		name  string
		key   string
		valid bool
	}{
		{"simple", "userId", true},
		{"hyphen and underscore", "a-b_c", true},
		{"minimum length", "ab", true},
		{"maximum length", longest, true},
		{"empty", "", false},
		{"too short", "a", false},
		{"too long", longest + "a", false},
		{"leading uppercase", "UserId", false},
		{"leading digit", "1id", false},
		{"space", "user id", false},
		{"dot", "user.id", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info := NewErrorInfo("ABC", "", map[string]string{tt.key: "v"})
			if _, kept := info.Metadata[tt.key]; kept != tt.valid {
				t.Errorf("key %q kept = %t, want %t", tt.key, kept, tt.valid)
			}
			if !tt.valid && info.Metadata != nil {
				t.Errorf("Metadata = %v, want nil", info.Metadata)
			}
		})
	}

	t.Run("mixed keys are filtered", func(t *testing.T) {
		got := NewErrorInfo("ABC", "", map[string]string{"good": "1", "Bad": "2"}).Metadata
		if want := map[string]string{"good": "1"}; !maps.Equal(got, want) {
			t.Errorf("Metadata = %v, want %v", got, want)
		}
	})

	t.Run("input map is copied", func(t *testing.T) {
		input := map[string]string{"key": "before"}
		info := NewErrorInfo("ABC", "", input)
		input["key"] = "after"
		if got := info.Metadata["key"]; got != "before" {
			t.Errorf("Metadata[key] = %q, want before", got)
		}
	})
}

func TestNewRetryInfo(t *testing.T) {
	tests := []struct {
		delay time.Duration
		want  string
	}{
		{time.Nanosecond, "0.000000001s"},
		{500 * time.Millisecond, "0.5s"},
		{1500 * time.Millisecond, "1.5s"},
		{90 * time.Second, "90s"},
		{2 * time.Hour, "7200s"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			info := NewRetryInfo(tt.delay)
			if info == nil {
				t.Fatal("NewRetryInfo() = nil")
			}
			if info.RetryDelay != tt.want {
				t.Errorf("RetryDelay = %q, want %q", info.RetryDelay, tt.want)
			}
			if got := info.Duration(); got != tt.delay {
				t.Errorf("Duration() = %v, want %v", got, tt.delay)
			}
		})
	}

	for _, delay := range []time.Duration{0, -time.Second} {
		if got := NewRetryInfo(delay); got != nil {
			t.Errorf("NewRetryInfo(%v) = %+v, want nil", delay, got)
		}
	}
}

func TestRetryInfoDurationInvalid(t *testing.T) {
	tests := map[string]*RetryInfo{
		"nil":       nil,
		"empty":     {},
		"garbage":   {RetryDelay: "soon"},
		"no suffix": {RetryDelay: "90"},
	}

	for name, info := range tests {
		t.Run(name, func(t *testing.T) {
			if got := info.Duration(); got != 0 {
				t.Errorf("Duration() = %v, want 0", got)
			}
		})
	}
}

// Covers the constructors that return nil for missing required input.
func TestConstructorsRequiredFields(t *testing.T) {
	tests := []struct {
		name    string
		gotNil  bool
		wantNil bool
	}{
		{"DebugInfo empty detail", NewDebugInfo("", "stack") == nil, true},
		{"DebugInfo without stack", NewDebugInfo("boom") == nil, false},
		{"FieldViolation empty field", NewFieldViolation("", "desc", "R") == nil, true},
		{"FieldViolation empty description", NewFieldViolation("f", "", "R") == nil, true},
		{"FieldViolation empty reason", NewFieldViolation("f", "desc", "") == nil, false},
		{"BadRequest no violations", NewBadRequest() == nil, true},
		{"RequestInfo empty ID", NewRequestInfo("", "data") == nil, true},
		{"RequestInfo empty serving data", NewRequestInfo("req-1", "") == nil, false},
		{"ResourceInfo empty type", NewResourceInfo("", "name", "", "") == nil, true},
		{"ResourceInfo empty name", NewResourceInfo("user", "", "", "") == nil, true},
		{"ResourceInfo no optionals", NewResourceInfo("user", "1", "", "") == nil, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.gotNil != tt.wantNil {
				t.Errorf("returned nil = %t, want %t", tt.gotNil, tt.wantNil)
			}
		})
	}
}

// Pins the wire format: key names and omitted optional fields.
func TestDetailJSON(t *testing.T) {
	tests := []struct {
		name   string
		detail any
		want   string
	}{
		{
			"ErrorInfo",
			NewErrorInfo("ABC", "d.test", nil),
			`{"@type":"` + DetailErrorInfo + `","reason":"ABC","domain":"d.test"}`,
		},
		{
			"RetryInfo",
			NewRetryInfo(90 * time.Second),
			`{"@type":"` + DetailRetryInfo + `","retryDelay":"90s"}`,
		},
		{
			"DebugInfo",
			NewDebugInfo("boom"),
			`{"@type":"` + DetailDebugInfo + `","detail":"boom"}`,
		},
		{
			"BadRequest",
			NewBadRequest(FieldViolation{Field: "email", Description: "Required."}),
			`{"@type":"` + DetailBadRequest + `","fieldViolations":[{"field":"email","description":"Required."}]}`,
		},
		{
			"RequestInfo",
			NewRequestInfo("req-1", ""),
			`{"@type":"` + DetailRequestInfo + `","requestId":"req-1"}`,
		},
		{
			"ResourceInfo",
			NewResourceInfo("user", "1", "", ""),
			`{"@type":"` + DetailResourceInfo + `","resourceType":"user","resourceName":"1"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := json.Marshal(tt.detail)
			if err != nil {
				t.Fatalf("Marshal() error: %v", err)
			}
			if string(got) != tt.want {
				t.Errorf("JSON =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}
