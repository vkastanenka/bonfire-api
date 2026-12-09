package errs

import (
	"errors"
	"maps"
	"slices"
	"testing"
	"time"
)

// urls returns the type URLs of s.Details in order.
func urls(s Status) []string {
	out := make([]string, len(s.Details))
	for i, d := range s.Details {
		out[i] = d.TypeURL()
	}
	return out
}

// mustFormatter returns a Formatter for domain or fails the test.
func mustFormatter(t *testing.T, domain string) Formatter {
	t.Helper()
	f, err := NewFormatter(domain)
	if err != nil {
		t.Fatalf("NewFormatter(%q): %v", domain, err)
	}
	return f
}

func TestNewFormatter(t *testing.T) {
	t.Run("valid domain", func(t *testing.T) {
		f, err := NewFormatter("api.example.com")

		// Ensure valid domain constructs Formatter without error.
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		// Ensure Domain() returns the configured domain.
		if f.Domain() != "api.example.com" {
			t.Errorf("Domain() = %q", f.Domain())
		}
	})

	t.Run("empty domain", func(t *testing.T) {
		f, err := NewFormatter("")

		// Ensure empty domain returns ErrEmptyDomain.
		if !errors.Is(err, ErrEmptyDomain) {
			t.Fatalf("err = %v, want ErrEmptyDomain", err)
		}
		// Ensure failed construction returns a zero Formatter.
		if f != (Formatter{}) {
			t.Error("expected zero Formatter on error")
		}
	})

	t.Run("ErrEmptyDomain identity", func(t *testing.T) {
		// Ensure ErrEmptyDomain uses CodeInternal and expected reason.
		if ErrEmptyDomain.Code() != CodeInternal || ErrEmptyDomain.Reason() != "ERRS_FORMATTER_DOMAIN_EMPTY" {
			t.Errorf("got %v / %q", ErrEmptyDomain.Code(), ErrEmptyDomain.Reason())
		}
	})
}

func TestFormatterDomain(t *testing.T) {
	// Ensure zero-value Formatter reports unsetDomain.
	if got := (Formatter{}).Domain(); got != unsetDomain {
		t.Errorf("zero Formatter domain = %q, want %q", got, unsetDomain)
	}
	// Ensure configured Formatter reports its domain.
	if got := mustFormatter(t, "x.example.com").Domain(); got != "x.example.com" {
		t.Errorf("domain = %q", got)
	}
}

func TestFormatPublicError(t *testing.T) {
	f := mustFormatter(t, "api.example.com")
	help := NewHelp(NewHelpLink("docs", "https://example.com"))
	e := New(CodeNotFound, "USER_MISSING", "no such user", Config{
		Metadata:   map[string]string{"userId": "42"},
		RetryDelay: 1500 * time.Millisecond,
		Details:    []Detail{help},
	})

	s := f.Format(e, "req-1")

	// Ensure public error preserves code and message.
	if s.Code != CodeNotFound || s.Message != "no such user" {
		t.Errorf("code/message = %v / %q", s.Code, s.Message)
	}

	want := []string{DetailErrorInfo, DetailRetryInfo, DetailRequestInfo, DetailHelp}
	// Ensure details appear in expected order.
	if got := urls(s); !slices.Equal(got, want) {
		t.Fatalf("details = %v, want %v", got, want)
	}

	info := s.Details[0].(ErrorInfo)
	// Ensure ErrorInfo carries reason, domain, and type.
	if info.Type != DetailErrorInfo || info.Reason != "USER_MISSING" || info.Domain != "api.example.com" {
		t.Errorf("ErrorInfo = %+v", info)
	}
	// Ensure ErrorInfo preserves metadata on public errors.
	if !maps.Equal(info.Metadata, map[string]string{"userId": "42"}) {
		t.Errorf("metadata = %v", info.Metadata)
	}
	// Ensure RetryInfo formats RetryDelay as proto3 duration string.
	if got := s.Details[1].(RetryInfo).RetryDelay; got != "1.5s" {
		t.Errorf("RetryDelay = %q", got)
	}
	// Ensure RequestInfo records the request ID.
	if got := s.Details[2].(RequestInfo).RequestID; got != "req-1" {
		t.Errorf("RequestID = %q", got)
	}
}

func TestFormatMinimal(t *testing.T) {
	f := mustFormatter(t, "api.example.com")

	// No retry delay and no request ID: only ErrorInfo. Reason defaults to the code name.
	s := f.Format(New(CodeAborted, "", ""), "")
	// Ensure only ErrorInfo is emitted when no optional details apply.
	if got := urls(s); !slices.Equal(got, []string{DetailErrorInfo}) {
		t.Fatalf("details = %v", got)
	}
	info := s.Details[0].(ErrorInfo)
	// Ensure reason defaults to code name and metadata is nil.
	if info.Reason != "ABORTED" || info.Metadata != nil {
		t.Errorf("ErrorInfo = %+v", info)
	}
	// Ensure message defaults to the code's default message.
	if s.Message != CodeAborted.DefaultMessage() {
		t.Errorf("message = %q", s.Message)
	}
}

func TestFormatPrivateCodes(t *testing.T) {
	f := mustFormatter(t, "api.example.com")
	ctors := map[string]func(reason, message string, cfg ...Config) *Error{
		"Internal": Internal,
		"Unknown":  Unknown,
		"DataLoss": DataLoss,
	}
	for name, ctor := range ctors {
		t.Run(name, func(t *testing.T) {
			e := ctor("CUSTOM_REASON", "secret internals", Config{
				Metadata:   map[string]string{"secret": "value"},
				RetryDelay: 2 * time.Second,
				Cause:      errors.New("db password wrong"),
				Details:    []Detail{NewHelp(NewHelpLink("d", "u")), NewDebugInfo("trace")},
			})

			s := f.Format(e, "req-9")

			// Ensure private code is preserved.
			if s.Code != e.Code() {
				t.Errorf("code = %v, want %v", s.Code, e.Code())
			}
			// Ensure custom message is replaced with the code's default message.
			if s.Message != e.Code().DefaultMessage() {
				t.Errorf("message leaked: %q", s.Message)
			}
			// Only formatter-owned details survive; RetryInfo and RequestInfo are still emitted.
			want := []string{DetailErrorInfo, DetailRetryInfo, DetailRequestInfo}
			// Ensure custom details and DebugInfo are withheld for private codes.
			if got := urls(s); !slices.Equal(got, want) {
				t.Fatalf("details = %v, want %v", got, want)
			}
			info := s.Details[0].(ErrorInfo)
			// Ensure ErrorInfo reason falls back to code name for private codes.
			if info.Reason != e.Code().String() {
				t.Errorf("reason = %q, want code name %q", info.Reason, e.Code().String())
			}
			// Ensure metadata is withheld for private codes.
			if info.Metadata != nil {
				t.Errorf("metadata leaked: %v", info.Metadata)
			}
			// Ensure RetryInfo and RequestInfo still reflect delay and request ID.
			if s.Details[1].(RetryInfo).RetryDelay != "2s" || s.Details[2].(RequestInfo).RequestID != "req-9" {
				t.Error("RetryInfo/RequestInfo not populated")
			}
		})
	}
}

func TestFormatNilAndZeroError(t *testing.T) {
	f := mustFormatter(t, "api.example.com")
	for name, e := range map[string]*Error{"nil": nil, "zero": {}} {
		t.Run(name, func(t *testing.T) {
			s := f.Format(e, "")
			// Ensure nil and zero errors format as CodeUnknown with default message.
			if s.Code != CodeUnknown || s.Message != CodeUnknown.DefaultMessage() {
				t.Errorf("code/message = %v / %q", s.Code, s.Message)
			}
			// Ensure only ErrorInfo is emitted.
			if got := urls(s); !slices.Equal(got, []string{DetailErrorInfo}) {
				t.Fatalf("details = %v", got)
			}
			// Ensure ErrorInfo reason is UNKNOWN.
			if r := s.Details[0].(ErrorInfo).Reason; r != "UNKNOWN" {
				t.Errorf("reason = %q", r)
			}
		})
	}
}

func TestFormatZeroValueFormatterUsesUnsetDomain(t *testing.T) {
	s := (Formatter{}).Format(New(CodeNotFound, "", ""), "")
	// Ensure zero-value Formatter stamps unsetDomain onto ErrorInfo.
	if d := s.Details[0].(ErrorInfo).Domain; d != unsetDomain {
		t.Errorf("domain = %q, want %q", d, unsetDomain)
	}
}

func TestFormatDetailFiltering(t *testing.T) {
	f := mustFormatter(t, "api.example.com")

	help1 := NewHelp(NewHelpLink("first", "u1"))
	help2 := NewHelp(NewHelpLink("second", "u2"))
	bad := NewBadRequest(NewFieldViolation("name", "required", ""))
	quota := NewQuotaFailure(NewQuotaViolation("project", "too many"))
	pre := NewPreconditionFailure(NewPreconditionViolation("TOS", "user", "not accepted"))
	res := NewResourceInfo("book", "books/1", "", "")
	loc := NewLocalizedMessage("en-US", "hello")

	tests := []struct {
		name    string
		details []Detail
		want    []string // custom detail type URLs expected after ErrorInfo
	}{
		{"no details", nil, nil},
		{"DebugInfo is never client safe", []Detail{NewDebugInfo("x", "stack")}, nil},
		{
			"empty slice-only details are dropped",
			[]Detail{NewQuotaFailure(), NewPreconditionFailure(), NewBadRequest(), NewHelp()},
			nil,
		},
		{"first of each type wins", []Detail{help1, help2}, []string{DetailHelp}},
		{"empty detail does not block a later populated one", []Detail{NewHelp(), help1}, []string{DetailHelp}},
		{
			"all other client-safe types are kept in order",
			[]Detail{bad, quota, pre, res, loc, help1},
			[]string{DetailBadRequest, DetailQuotaFailure, DetailPreconditionFailure, DetailResourceInfo, DetailLocalizedMessage, DetailHelp},
		},
		{
			"mixed",
			[]Detail{NewDebugInfo("x"), NewBadRequest(), bad, help1, help2},
			[]string{DetailBadRequest, DetailHelp},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := f.Format(New(CodeInvalidArgument, "", "", Config{Details: tt.details}), "")
			want := append([]string{DetailErrorInfo}, tt.want...)
			// Ensure filtered details match expected order and types.
			if got := urls(s); !slices.Equal(got, want) {
				t.Errorf("details = %v, want %v", got, want)
			}
		})
	}

	t.Run("the first populated detail is the one kept", func(t *testing.T) {
		s := f.Format(New(CodeInvalidArgument, "", "", Config{Details: []Detail{NewHelp(), help1, help2}}), "")
		got := s.Details[1].(Help)
		// Ensure first populated detail is kept rather than a later duplicate.
		if len(got.Links) != 1 || got.Links[0].Description != "first" {
			t.Errorf("Help = %+v", got)
		}
	})

	t.Run("reserved types attached to the error are replaced by formatter-owned ones", func(t *testing.T) {
		e := New(CodeNotFound, "USER_MISSING", "", Config{
			RetryDelay: time.Second,
			Details: []Detail{
				NewErrorInfo("SPOOFED", "evil.example.com", nil),
				NewRetryInfo(time.Hour),
				NewRequestInfo("spoofed-id", ""),
			},
		})
		s := f.Format(e, "real-id")

		want := []string{DetailErrorInfo, DetailRetryInfo, DetailRequestInfo}
		// Ensure attached reserved details do not duplicate or replace formatter-owned ones.
		if got := urls(s); !slices.Equal(got, want) {
			t.Fatalf("details = %v, want %v", got, want)
		}
		// Ensure ErrorInfo comes from formatter/error rather than attached ErrorInfo.
		if info := s.Details[0].(ErrorInfo); info.Reason != "USER_MISSING" || info.Domain != "api.example.com" {
			t.Errorf("ErrorInfo = %+v", info)
		}
		// Ensure RetryInfo uses error's RetryDelay rather than attached RetryInfo.
		if s.Details[1].(RetryInfo).RetryDelay != "1s" {
			t.Errorf("RetryInfo = %+v", s.Details[1])
		}
		// Ensure RequestInfo uses passed requestID rather than attached RequestInfo.
		if s.Details[2].(RequestInfo).RequestID != "real-id" {
			t.Errorf("RequestInfo = %+v", s.Details[2])
		}
	})

	t.Run("reserved types are skipped even with no formatter-owned counterpart", func(t *testing.T) {
		// No retry delay and no request ID: attached RetryInfo/RequestInfo must not leak through.
		e := New(CodeNotFound, "", "", Config{Details: []Detail{NewRetryInfo(time.Hour), NewRequestInfo("x", "")}})
		// Ensure attached reserved details are omitted when no delay or request ID is set.
		if got := urls(f.Format(e, "")); !slices.Equal(got, []string{DetailErrorInfo}) {
			t.Errorf("details = %v", got)
		}
	})
}
