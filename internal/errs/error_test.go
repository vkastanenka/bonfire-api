package errs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"testing"
	"time"
)

// mustPanic fails t if f does not panic.
func mustPanic(t *testing.T, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Error("expected panic, got none")
		}
	}()
	f()
}

func TestNew(t *testing.T) {
	t.Run("explicit values", func(t *testing.T) {
		e := New(CodeNotFound, "USER_MISSING", "no such user")

		// Ensure explicit code, reason, and message are preserved.
		if e.Code() != CodeNotFound || e.Reason() != "USER_MISSING" || e.Message() != "no such user" {
			t.Fatalf("got %v / %q / %q", e.Code(), e.Reason(), e.Message())
		}
		// Ensure optional fields default to empty or nil when omitted.
		if e.Details() != nil || e.Metadata() != nil || e.RetryDelay() != 0 || e.Unwrap() != nil {
			t.Error("expected no details, metadata, retry delay or cause")
		}
	})

	t.Run("defaults empty reason and message", func(t *testing.T) {
		e := New(CodeNotFound, "", "")

		// Ensure empty reason defaults to the code name.
		if e.Reason() != CodeNotFound.String() {
			t.Errorf("reason = %q", e.Reason())
		}
		// Ensure empty message defaults to the code's default message.
		if e.Message() != CodeNotFound.DefaultMessage() {
			t.Errorf("message = %q", e.Message())
		}
	})

	t.Run("panics on invalid code", func(t *testing.T) {
		for _, c := range []Code{CodeOK, -99, -1, 17, 99} {
			// Ensure CodeOK and out-of-range codes panic.
			mustPanic(t, func() { New(c, "", "") })
		}
	})

	t.Run("panics on invalid reason", func(t *testing.T) {
		for _, r := range []string{"A", "a_b", "Ab", "AB_", "_AB", "A__B", "1AB", "AB-C", "AB C", strings.Repeat("A", 64)} {
			// Ensure malformed reason strings panic.
			mustPanic(t, func() { New(CodeInternal, r, "") })
		}
	})
}

func TestValidReason(t *testing.T) {
	valid := []string{"AB", "A1", "NOT_FOUND", "A_B1", "A1_2B", strings.Repeat("A", 63)}
	invalid := []string{"", "A", "a_b", "Ab", "AB_", "_AB", "A__B", "1AB", "AB-C", "AB.C", strings.Repeat("A", 64)}
	for _, s := range valid {
		// Ensure valid reason formats return true.
		if !validReason(s) {
			t.Errorf("validReason(%q) = false, want true", s)
		}
	}
	for _, s := range invalid {
		// Ensure invalid reason formats return false.
		if validReason(s) {
			t.Errorf("validReason(%q) = true, want false", s)
		}
	}
}

func TestValidMetadataKey(t *testing.T) {
	valid := []string{"ab", "a1", "a-b_C1", "fooBar", strings.Repeat("a", 64)}
	invalid := []string{"", "a", "Ab", "1a", "-a", "a b", "a.b", strings.Repeat("a", 65)}
	for _, k := range valid {
		// Ensure valid metadata keys return true.
		if !validMetadataKey(k) {
			t.Errorf("validMetadataKey(%q) = false, want true", k)
		}
	}
	for _, k := range invalid {
		// Ensure invalid metadata keys return false.
		if validMetadataKey(k) {
			t.Errorf("validMetadataKey(%q) = true, want false", k)
		}
	}
}

func TestConfig(t *testing.T) {
	cause := errors.New("cause")
	base := New(CodeAborted, "", "",
		Config{
			Details:    []Detail{NewHelp(), nil, NewDebugInfo("x")},
			Metadata:   map[string]string{"good": "1", "Bad": "2", "x": "3"},
			RetryDelay: time.Second,
			Cause:      cause,
		})

	t.Run("applies fields, skips nil details and invalid metadata keys", func(t *testing.T) {
		// Ensure nil details are skipped when populating Details.
		if got := len(base.Details()); got != 2 {
			t.Errorf("details = %d, want 2", got)
		}
		// Ensure invalid metadata keys are dropped while keeping valid entries.
		if got := base.Metadata(); !maps.Equal(got, map[string]string{"good": "1"}) {
			t.Errorf("metadata = %v", got)
		}
		// Ensure RetryDelay and Cause are applied.
		if base.RetryDelay() != time.Second || base.Unwrap() != cause {
			t.Error("retry delay or cause not applied")
		}
	})

	t.Run("zero config is a no-op", func(t *testing.T) {
		e := base.With(Config{})

		// Ensure an empty Config leaves existing fields unchanged.
		if len(e.Details()) != 2 || e.RetryDelay() != time.Second || e.Unwrap() != cause || len(e.Metadata()) != 1 {
			t.Error("zero config changed the error")
		}
	})

	t.Run("details append, metadata merges, delay and cause override", func(t *testing.T) {
		other := errors.New("other")
		e := base.With(Config{
			Details:    []Detail{NewRetryInfo(0)},
			Metadata:   map[string]string{"good": "2", "more": "3"},
			RetryDelay: 2 * time.Second,
			Cause:      other,
		})

		// Ensure new details append to existing details.
		if len(e.Details()) != 3 {
			t.Errorf("details = %d, want 3", len(e.Details()))
		}
		// Ensure metadata merges and overwrites matching keys.
		if want := map[string]string{"good": "2", "more": "3"}; !maps.Equal(e.Metadata(), want) {
			t.Errorf("metadata = %v, want %v", e.Metadata(), want)
		}
		// Ensure RetryDelay and Cause override prior values.
		if e.RetryDelay() != 2*time.Second || e.Unwrap() != other {
			t.Error("override failed")
		}
	})

	t.Run("negative retry delay clamps to zero", func(t *testing.T) {
		// Ensure negative RetryDelay clamps to 0.
		if d := base.With(Config{RetryDelay: -time.Second}).RetryDelay(); d != 0 {
			t.Errorf("retry delay = %v, want 0", d)
		}
	})

	t.Run("multiple configs apply in order", func(t *testing.T) {
		e := New(CodeAborted, "", "", Config{RetryDelay: time.Second}, Config{RetryDelay: 3 * time.Second})

		// Ensure later Config values win when multiple configs are passed.
		if e.RetryDelay() != 3*time.Second {
			t.Errorf("retry delay = %v", e.RetryDelay())
		}
	})

	t.Run("all invalid metadata yields nil", func(t *testing.T) {
		e := New(CodeAborted, "", "", Config{Metadata: map[string]string{"A": "1"}})

		// Ensure metadata is nil when all supplied keys are invalid.
		if e.Metadata() != nil {
			t.Errorf("metadata = %v, want nil", e.Metadata())
		}
	})
}

func TestWithHelpers(t *testing.T) {
	base := New(CodeNotFound, "USER_MISSING", "m")
	cause := errors.New("c")

	// Ensure WithCause sets Cause.
	if e := base.WithCause(cause); e.Unwrap() != cause {
		t.Error("WithCause")
	}
	// Ensure WithMetadata sets valid metadata entries.
	if e := base.WithMetadata(map[string]string{"ab": "1"}); e.Metadata()["ab"] != "1" {
		t.Error("WithMetadata")
	}
	// Ensure WithDetails appends details.
	if e := base.WithDetails(NewHelp()); len(e.Details()) != 1 {
		t.Error("WithDetails")
	}
	// Ensure WithRetryDelay sets RetryDelay.
	if e := base.WithRetryDelay(time.Minute); e.RetryDelay() != time.Minute {
		t.Error("WithRetryDelay")
	}

	var nilErr *Error
	// Ensure With and With* helpers return nil on a nil receiver.
	if nilErr.With(Config{Cause: cause}) != nil || nilErr.WithCause(cause) != nil ||
		nilErr.WithMetadata(nil) != nil || nilErr.WithDetails() != nil || nilErr.WithRetryDelay(1) != nil {
		t.Error("With* on nil receiver must return nil")
	}
}

func TestImmutability(t *testing.T) {
	cause := errors.New("c")
	base := New(CodeNotFound, "USER_MISSING", "m",
		Config{Metadata: map[string]string{"k1": "v"}, Details: []Detail{NewHelp()}})

	t.Run("With does not mutate the original", func(t *testing.T) {
		derived := base.With(Config{
			Cause:      cause,
			RetryDelay: time.Second,
			Metadata:   map[string]string{"k2": "v"},
			Details:    []Detail{NewDebugInfo("d")},
		})

		// Ensure original error fields remain unchanged after With.
		if base.Unwrap() != nil || base.RetryDelay() != 0 || len(base.Metadata()) != 1 || len(base.Details()) != 1 {
			t.Error("original was modified")
		}
		// Ensure With returns a distinct *Error pointer.
		if derived == base {
			t.Error("With returned the same pointer")
		}
	})

	t.Run("input metadata is copied", func(t *testing.T) {
		src := map[string]string{"k2": "v"}
		e := base.WithMetadata(src)
		src["k2"] = "changed"

		// Ensure mutating caller metadata map does not affect derived error.
		if e.Metadata()["k2"] != "v" {
			t.Error("metadata aliases caller's map")
		}
	})

	t.Run("returned metadata is a copy", func(t *testing.T) {
		m := base.Metadata()
		m["k1"] = "changed"

		// Ensure mutating map returned by Metadata does not affect internal state.
		if base.Metadata()["k1"] != "v" {
			t.Error("Metadata() exposes internal map")
		}
	})

	t.Run("input and returned details are deep copies", func(t *testing.T) {
		bad := NewBadRequest(NewFieldViolation("a", "d", "r"))
		e := base.WithDetails(bad)
		bad.FieldViolations[0].Field = "mutated"

		got := e.Details()
		br := got[len(got)-1].(BadRequest)

		// Ensure mutating caller detail after WithDetails does not affect error.
		if br.FieldViolations[0].Field != "a" {
			t.Error("detail aliases caller's value")
		}
		br.FieldViolations[0].Field = "mutated"
		again := e.Details()

		// Ensure mutating returned detail does not affect subsequent Details() calls.
		if again[len(again)-1].(BadRequest).FieldViolations[0].Field != "a" {
			t.Error("Details() exposes internal state")
		}
	})
}

func TestNilAndZeroReceivers(t *testing.T) {
	var nilErr *Error
	// Ensure nil receiver defaults Code, Reason, and Message to Unknown.
	if nilErr.Code() != CodeUnknown || nilErr.Reason() != "UNKNOWN" ||
		nilErr.Message() != CodeUnknown.DefaultMessage() {
		t.Error("nil receiver accessors")
	}
	// Ensure nil receiver returns zero/nil for optional fields.
	if nilErr.RetryDelay() != 0 || nilErr.Details() != nil || nilErr.Metadata() != nil || nilErr.Unwrap() != nil {
		t.Error("nil receiver collections")
	}
	// Ensure nil receiver Error() returns "<nil>".
	if nilErr.Error() != "<nil>" {
		t.Errorf("Error() = %q", nilErr.Error())
	}

	zero := &Error{}
	// Ensure zero-value *Error defaults Code, Reason, and Message to Unknown.
	if zero.Code() != CodeUnknown || zero.Reason() != "UNKNOWN" || zero.Message() != CodeUnknown.DefaultMessage() {
		t.Errorf("zero value: %v %q %q", zero.Code(), zero.Reason(), zero.Message())
	}

	outOfRange := &Error{code: 99}
	// Ensure out-of-range code normalizes to CodeUnknown and UNKNOWN reason.
	if outOfRange.Code() != CodeUnknown || outOfRange.Reason() != CodeUnknown.String() || outOfRange.Message() != CodeUnknown.DefaultMessage() {
		t.Errorf("out-of-range code: %v %q", outOfRange.Code(), outOfRange.Reason())
	}
}

func TestErrorString(t *testing.T) {
	cause := errors.New("boom")
	tests := []struct {
		name string
		err  *Error
		want string
	}{
		{"default reason", New(CodeNotFound, "", "gone"), "NOT_FOUND: gone"},
		{"custom reason", New(CodeNotFound, "USER_MISSING", "gone"), "NOT_FOUND (USER_MISSING): gone"},
		{"with cause", New(CodeInternal, "DB_DOWN", "oops", Config{Cause: cause}), "INTERNAL (DB_DOWN): oops: boom"},
	}
	for _, tt := range tests {
		// Ensure Error() formats code, optional reason, message, and optional cause.
		if got := tt.err.Error(); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestIs(t *testing.T) {
	sentinel := NotFound("USER_MISSING", "user not found")

	t.Run("derived errors match the sentinel", func(t *testing.T) {
		derived := sentinel.With(Config{
			Cause:    errors.New("x"),
			Metadata: map[string]string{"id": "1"},
			Details:  []Detail{NewHelp()},
		})

		// Ensure derived *Error matches its sentinel.
		if !errors.Is(derived, sentinel) {
			t.Error("derived error should match sentinel")
		}
		// Ensure wrapped derived *Error matches its sentinel.
		if !errors.Is(fmt.Errorf("wrap: %w", derived), sentinel) {
			t.Error("wrapped derived error should match sentinel")
		}
	})

	t.Run("message is not part of identity", func(t *testing.T) {
		// Ensure different message still matches sentinel with same code and reason.
		if !errors.Is(NotFound("USER_MISSING", "different"), sentinel) {
			t.Error("different message should still match")
		}
	})

	t.Run("different reason or code does not match", func(t *testing.T) {
		// Ensure mismatched reason does not match sentinel.
		if errors.Is(NotFound("OTHER", ""), sentinel) {
			t.Error("different reason matched")
		}
		// Ensure mismatched code does not match sentinel.
		if errors.Is(Aborted("USER_MISSING", ""), sentinel) {
			t.Error("different code matched")
		}
	})

	t.Run("non-Error and nil targets", func(t *testing.T) {
		// Ensure non-*Error target does not match.
		if sentinel.Is(errors.New("x")) {
			t.Error("matched non-*Error")
		}
		// Ensure nil *Error target does not match.
		if sentinel.Is((*Error)(nil)) {
			t.Error("matched nil *Error target")
		}
		var nilErr *Error
		// Ensure nil receiver does not match.
		if nilErr.Is(sentinel) {
			t.Error("nil receiver matched")
		}
	})

	t.Run("unwrap exposes cause", func(t *testing.T) {
		cause := errors.New("root")

		// Ensure errors.Is traverses into wrapped Cause.
		if !errors.Is(sentinel.WithCause(cause), cause) {
			t.Error("errors.Is should find cause")
		}
	})
}

func TestAs(t *testing.T) {
	e := NotFound("USER_MISSING", "")

	// Ensure As returns nil for nil error.
	if As(nil) != nil {
		t.Error("As(nil) should be nil")
	}
	// Ensure As returns nil for non-*Error.
	if As(errors.New("plain")) != nil {
		t.Error("As(plain) should be nil")
	}
	// Ensure As returns the *Error directly when given one.
	if As(e) != e {
		t.Error("As(direct) should return same pointer")
	}
	// Ensure As unwraps error chain to find *Error.
	if As(fmt.Errorf("wrap: %w", e)) != e {
		t.Error("As(wrapped) should find the *Error")
	}
}

func TestFrom(t *testing.T) {
	// Ensure From returns nil for nil error.
	if From(nil) != nil {
		t.Error("From(nil) should be nil")
	}

	t.Run("preserves existing *Error", func(t *testing.T) {
		e := NotFound("USER_MISSING", "")

		// Ensure From returns an existing *Error unchanged.
		if From(e) != e {
			t.Error("direct")
		}
		// Ensure From extracts an existing *Error from a wrapped error.
		if From(fmt.Errorf("wrap: %w", e)) != e {
			t.Error("wrapped")
		}
	})

	tests := []struct {
		name string
		err  error
		want Code
	}{
		{"canceled", context.Canceled, CodeCancelled},
		{"deadline", context.DeadlineExceeded, CodeDeadlineExceeded},
		{"wrapped canceled", fmt.Errorf("w: %w", context.Canceled), CodeCancelled},
		{"wrapped deadline", fmt.Errorf("w: %w", context.DeadlineExceeded), CodeDeadlineExceeded},
		{"plain", errors.New("boom"), CodeInternal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := From(tt.err)

			// Ensure mapped Code matches context or fallback classification.
			if e.Code() != tt.want {
				t.Errorf("code = %v, want %v", e.Code(), tt.want)
			}
			// Ensure Reason and Message use defaults for the mapped Code.
			if e.Reason() != tt.want.String() || e.Message() != tt.want.DefaultMessage() {
				t.Errorf("reason/message not defaulted: %q / %q", e.Reason(), e.Message())
			}
			// Ensure original error is retained as the Cause.
			if !errors.Is(e, tt.err) {
				t.Error("cause not retained")
			}
		})
	}
}

func TestLogValue(t *testing.T) {
	attrs := func(v slog.Value) map[string]slog.Value {
		t.Helper()
		if v.Kind() != slog.KindGroup {
			t.Fatalf("kind = %v, want group", v.Kind())
		}
		m := map[string]slog.Value{}
		for _, a := range v.Group() {
			m[a.Key] = a.Value
		}
		return m
	}

	t.Run("nil", func(t *testing.T) {
		var e *Error

		// Ensure nil *Error logs as string "<nil>".
		if v := e.LogValue(); v.Kind() != slog.KindString || v.String() != "<nil>" {
			t.Errorf("got %v", v)
		}
	})

	t.Run("minimal has only code, reason, message", func(t *testing.T) {
		m := attrs(New(CodeNotFound, "", "").LogValue())

		// Ensure minimal error logs only code, reason, and message attributes.
		if len(m) != 3 || m["code"].String() != "NOT_FOUND" || m["reason"].String() != "NOT_FOUND" ||
			m["message"].String() != CodeNotFound.DefaultMessage() {
			t.Errorf("got %v", m)
		}
	})

	t.Run("full includes all optional attrs", func(t *testing.T) {
		e := New(CodeUnavailable, "OVERLOADED", "busy", Config{
			Metadata:   map[string]string{"shard": "7"},
			RetryDelay: 2 * time.Second,
			Details:    []Detail{NewHelp()},
			Cause:      errors.New("upstream"),
		})
		m := attrs(e.LogValue())
		for _, k := range []string{"code", "reason", "message", "metadata", "retry_delay", "details", "cause"} {
			// Ensure all expected group attributes are present.
			if _, ok := m[k]; !ok {
				t.Errorf("missing %q", k)
			}
		}
		// Ensure retry_delay and cause values match configured values.
		if m["retry_delay"].Duration() != 2*time.Second || m["cause"].String() != "upstream" {
			t.Errorf("bad values: %v", m)
		}
	})
}

func TestConstructors(t *testing.T) {
	type ctor = func(reason, message string, cfg ...Config) *Error
	tests := []struct {
		name string
		fn   ctor
		code Code
	}{
		{"Cancelled", Cancelled, CodeCancelled},
		{"Unknown", Unknown, CodeUnknown},
		{"InvalidArgument", InvalidArgument, CodeInvalidArgument},
		{"DeadlineExceeded", DeadlineExceeded, CodeDeadlineExceeded},
		{"NotFound", NotFound, CodeNotFound},
		{"AlreadyExists", AlreadyExists, CodeAlreadyExists},
		{"PermissionDenied", PermissionDenied, CodePermissionDenied},
		{"ResourceExhausted", ResourceExhausted, CodeResourceExhausted},
		{"FailedPrecondition", FailedPrecondition, CodeFailedPrecondition},
		{"Aborted", Aborted, CodeAborted},
		{"OutOfRange", OutOfRange, CodeOutOfRange},
		{"Unimplemented", Unimplemented, CodeUnimplemented},
		{"Internal", Internal, CodeInternal},
		{"Unavailable", Unavailable, CodeUnavailable},
		{"DataLoss", DataLoss, CodeDataLoss},
		{"Unauthenticated", Unauthenticated, CodeUnauthenticated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := tt.fn("MY_REASON", "msg", Config{RetryDelay: time.Second})

			// Ensure constructor sets expected code, reason, and message.
			if e.Code() != tt.code || e.Reason() != "MY_REASON" || e.Message() != "msg" {
				t.Errorf("got %v / %q / %q", e.Code(), e.Reason(), e.Message())
			}
			// Ensure Config options are forwarded.
			if e.RetryDelay() != time.Second {
				t.Error("cfg not forwarded")
			}
			d := tt.fn("", "")

			// Ensure empty reason and message fall back to code defaults.
			if d.Reason() != tt.code.String() || d.Message() != tt.code.DefaultMessage() {
				t.Error("defaults not applied")
			}
		})
	}
}
