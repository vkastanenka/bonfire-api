package errs

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// mustDetail returns the detail of type T, failing the test if it is absent.
func mustDetail[T any](t *testing.T, e *Error) T {
	t.Helper()
	d, ok := detail[T](e)
	if !ok {
		t.Fatalf("detail %T not found", d)
	}
	return d
}

func TestNew(t *testing.T) {
	e := New(CodeNotFound, "User not found.")

	if e.Code != CodeNotFound || e.Message != "User not found." || e.Err != nil {
		t.Errorf("New() = %+v", e)
	}
	if len(e.Details) != 1 {
		t.Fatalf("len(Details) = %d, want 1", len(e.Details))
	}
	info := mustDetail[*ErrorInfo](t, e)
	if info.Reason != "NOT_FOUND" || info.Domain != getDomain() {
		t.Errorf("ErrorInfo = %+v", info)
	}

	if got := New(CodeNotFound, "").Message; got != CodeNotFound.Message() {
		t.Errorf("default Message = %q, want %q", got, CodeNotFound.Message())
	}
}

func TestConstructors(t *testing.T) {
	tests := []struct {
		err  *Error
		want Code
	}{
		{Cancelled(""), CodeCancelled},
		{Unknown(), CodeUnknown},
		{InvalidArgument(""), CodeInvalidArgument},
		{DeadlineExceeded(""), CodeDeadlineExceeded},
		{NotFound(""), CodeNotFound},
		{AlreadyExists(""), CodeAlreadyExists},
		{PermissionDenied(""), CodePermissionDenied},
		{ResourceExhausted(""), CodeResourceExhausted},
		{FailedPrecondition(""), CodeFailedPrecondition},
		{Aborted(""), CodeAborted},
		{OutOfRange(""), CodeOutOfRange},
		{Unimplemented(""), CodeUnimplemented},
		{Internal(""), CodeInternal},
		{Unavailable(""), CodeUnavailable},
		{DataLoss(""), CodeDataLoss},
		{Unauthenticated(""), CodeUnauthenticated},
	}

	for _, tt := range tests {
		t.Run(tt.want.Name(), func(t *testing.T) {
			if tt.err.Code != tt.want {
				t.Errorf("Code = %d, want %d", tt.err.Code, tt.want)
			}
			if got := tt.err.reason(); got != tt.want.Name() {
				t.Errorf("reason = %q, want %q", got, tt.want.Name())
			}
		})
	}
}

func TestErrorString(t *testing.T) {
	var nilErr *Error

	tests := []struct {
		name string
		err  *Error
		want string
	}{
		{"nil", nilErr, "<nil>"},
		{"plain", NotFound("missing"), "NOT_FOUND: missing"},
		{"wrapped", Internal("failed").Wrap(errors.New("disk full")), "INTERNAL: failed: disk full"},
		{"OK has no prefix", New(CodeOK, "fine"), "fine"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWrapUnwrap(t *testing.T) {
	cause := errors.New("cause")
	e := Internal("failed")

	if got := e.Wrap(cause); got != e {
		t.Error("Wrap() should return the same *Error")
	}
	if got := e.Unwrap(); got != cause {
		t.Errorf("Unwrap() = %v, want %v", got, cause)
	}
	if !errors.Is(e, cause) {
		t.Error("errors.Is(e, cause) = false, want true")
	}
}

func TestAs(t *testing.T) {
	e := NotFound("")

	tests := []struct {
		name string
		err  error
		want *Error
	}{
		{"nil", nil, nil},
		{"plain error", errors.New("x"), nil},
		{"direct", e, e},
		{"wrapped", fmt.Errorf("context: %w", e), e},
		{"joined", errors.Join(errors.New("x"), e), e},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := As(tt.err); got != tt.want {
				t.Errorf("As() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIs(t *testing.T) {
	usernameTaken := func() *Error { return AlreadyExists("").Reason("USERNAME_TAKEN") }
	emailTaken := func() *Error { return AlreadyExists("").Reason("EMAIL_TAKEN") }

	tests := []struct {
		name   string
		err    error
		target error
		want   bool
	}{
		{"same code and reason", usernameTaken(), usernameTaken(), true},
		{"message is ignored", NotFound("a"), NotFound("b"), true},
		{"wrapped err", fmt.Errorf("ctx: %w", usernameTaken()), usernameTaken(), true},
		{"match deeper in chain", Internal("").Wrap(usernameTaken()), usernameTaken(), true},
		{"different reason", usernameTaken(), emailTaken(), false},
		{"different code", NotFound("").Reason("SAME"), Internal("").Reason("SAME"), false},
		{"plain target", NotFound(""), errors.New("x"), false},
		{"wrapped target", NotFound(""), fmt.Errorf("ctx: %w", NotFound("")), false},
		{"nil *Error target", NotFound(""), (*Error)(nil), false},
		{"both without details", &Error{Code: CodeNotFound}, &Error{Code: CodeNotFound}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := errors.Is(tt.err, tt.target); got != tt.want {
				t.Errorf("errors.Is() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestIsCode(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"plain error", errors.New("x"), false},
		{"match", NotFound(""), true},
		{"wrapped match", fmt.Errorf("ctx: %w", NotFound("")), true},
		{"other code", Internal(""), false},
		// Only the outermost *Error in the chain is checked.
		{"outer code wins", Internal("").Wrap(NotFound("")), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsCode(tt.err, CodeNotFound); got != tt.want {
				t.Errorf("IsCode() = %t, want %t", got, tt.want)
			}
			if got := IsNotFound(tt.err); got != tt.want {
				t.Errorf("IsNotFound() = %t, want %t", got, tt.want)
			}
		})
	}
}

type notADetail struct{}

func TestDetail(t *testing.T) {
	t.Run("ignores unusable values", func(t *testing.T) {
		e := Internal("")
		for _, d := range []any{nil, "text", notADetail{}, (*RequestInfo)(nil), &RequestInfo{}} {
			e.Detail(d)
		}
		if len(e.Details) != 1 {
			t.Errorf("len(Details) = %d, want 1", len(e.Details))
		}
	})

	t.Run("replaces same type in place", func(t *testing.T) {
		e := Internal("").Request("first", "").Resource("user", "1", "", "").Request("second", "")
		if len(e.Details) != 3 {
			t.Fatalf("len(Details) = %d, want 3", len(e.Details))
		}
		got, ok := e.Details[1].(*RequestInfo)
		if !ok || got.RequestID != "second" {
			t.Errorf("Details[1] = %+v, want second RequestInfo", e.Details[1])
		}
	})
}

func TestReason(t *testing.T) {
	t.Run("updates and keeps metadata", func(t *testing.T) {
		e := NotFound("").Meta("userId", "1").Reason("USER_MISSING")
		info := mustDetail[*ErrorInfo](t, e)
		if info.Reason != "USER_MISSING" || info.Metadata["userId"] != "1" {
			t.Errorf("ErrorInfo = %+v", info)
		}
		if len(e.Details) != 1 {
			t.Errorf("len(Details) = %d, want 1", len(e.Details))
		}
	})

	t.Run("invalid reason is ignored", func(t *testing.T) {
		if got := NotFound("").Reason("bad reason").reason(); got != "NOT_FOUND" {
			t.Errorf("reason = %q, want NOT_FOUND", got)
		}
	})

	t.Run("creates ErrorInfo if absent", func(t *testing.T) {
		e := (&Error{Code: CodeNotFound}).Reason("USER_MISSING")
		if got := e.reason(); got != "USER_MISSING" {
			t.Errorf("reason = %q, want USER_MISSING", got)
		}
	})

	t.Run("does not leak between errors", func(t *testing.T) {
		NotFound("").Reason("CHANGED")
		if got := NotFound("").reason(); got != "NOT_FOUND" {
			t.Errorf("reason = %q, want NOT_FOUND", got)
		}
	})
}

func TestMeta(t *testing.T) {
	t.Run("adds and overwrites", func(t *testing.T) {
		e := NotFound("").Meta("userId", "1").Meta("userId", "2").Meta("channelId", "3")
		md := mustDetail[*ErrorInfo](t, e).Metadata
		if len(md) != 2 || md["userId"] != "2" || md["channelId"] != "3" {
			t.Errorf("Metadata = %v", md)
		}
	})

	t.Run("invalid key is ignored", func(t *testing.T) {
		e := NotFound("").Meta("Bad Key", "1")
		if md := mustDetail[*ErrorInfo](t, e).Metadata; md != nil {
			t.Errorf("Metadata = %v, want nil", md)
		}
	})

	t.Run("creates ErrorInfo if absent", func(t *testing.T) {
		e := (&Error{Code: CodeNotFound}).Meta("userId", "1")
		info := mustDetail[*ErrorInfo](t, e)
		if info.Reason != "NOT_FOUND" || info.Metadata["userId"] != "1" {
			t.Errorf("ErrorInfo = %+v", info)
		}
	})
}

func TestDetailBuilders(t *testing.T) {
	e := Internal("").
		Retry(time.Second).
		DebugInfo("boom", "frame1").
		Request("req-1", "node-a").
		Resource("user", "1", "owner", "desc")

	if got := mustDetail[*RetryInfo](t, e).Duration(); got != time.Second {
		t.Errorf("retry = %v, want 1s", got)
	}
	if got := mustDetail[*DebugInfo](t, e); got.Detail != "boom" || len(got.StackEntries) != 1 {
		t.Errorf("DebugInfo = %+v", got)
	}
	if got := mustDetail[*RequestInfo](t, e); got.RequestID != "req-1" || got.ServingData != "node-a" {
		t.Errorf("RequestInfo = %+v", got)
	}
	if got := mustDetail[*ResourceInfo](t, e); got.ResourceName != "1" || got.Owner != "owner" {
		t.Errorf("ResourceInfo = %+v", got)
	}
}

func TestDetailBuildersEmptyInput(t *testing.T) {
	e := Internal("").
		Retry(0).
		DebugInfo("").
		FieldViolation("", "", "").
		Request("", "").
		Resource("", "", "", "")

	if len(e.Details) != 1 {
		t.Errorf("len(Details) = %d, want only ErrorInfo", len(e.Details))
	}

	// Empty input must not erase an existing detail.
	e.Retry(time.Second).Retry(0)
	if got := mustDetail[*RetryInfo](t, e).Duration(); got != time.Second {
		t.Errorf("retry = %v, want 1s", got)
	}
}

func TestFieldViolation(t *testing.T) {
	e := InvalidArgument("").
		FieldViolation("email", "Required.", "REQUIRED").
		FieldViolation("", "ignored", "").
		FieldViolation("username", "Too short.", "")

	got := mustDetail[*BadRequest](t, e).FieldViolations
	if len(got) != 2 || got[0].Field != "email" || got[1].Field != "username" {
		t.Errorf("FieldViolations = %+v", got)
	}
	if len(e.Details) != 2 {
		t.Errorf("len(Details) = %d, want 2", len(e.Details))
	}
}

func TestNilReceiver(t *testing.T) {
	var e *Error

	calls := map[string]func() *Error{
		"Wrap":           func() *Error { return e.Wrap(errors.New("x")) },
		"Detail":         func() *Error { return e.Detail(NewDebugInfo("x")) },
		"Reason":         func() *Error { return e.Reason("ABC") },
		"Meta":           func() *Error { return e.Meta("key", "v") },
		"Retry":          func() *Error { return e.Retry(time.Second) },
		"DebugInfo":      func() *Error { return e.DebugInfo("x") },
		"FieldViolation": func() *Error { return e.FieldViolation("f", "d", "") },
		"Request":        func() *Error { return e.Request("id", "") },
		"Resource":       func() *Error { return e.Resource("t", "n", "", "") },
	}

	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			if got := call(); got != nil {
				t.Errorf("got %v, want nil", got)
			}
		})
	}

	if got := e.Unwrap(); got != nil {
		t.Errorf("Unwrap() = %v, want nil", got)
	}
}
