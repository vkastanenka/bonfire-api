package errs

import (
	"math"
	"testing"
)

func TestCode(t *testing.T) {
	// Expected values are written out as literals, not read from the codes
	// table, so that an accidental edit to the table fails the test.
	tests := []struct {
		code        Code
		wantValue   int32
		wantName    string
		wantStatus  int
		wantPrivate bool
	}{
		{CodeOK, 0, "OK", 200, false},
		{CodeCancelled, 1, "CANCELLED", 499, false},
		{CodeUnknown, 2, "UNKNOWN", 500, true},
		{CodeInvalidArgument, 3, "INVALID_ARGUMENT", 400, false},
		{CodeDeadlineExceeded, 4, "DEADLINE_EXCEEDED", 504, false},
		{CodeNotFound, 5, "NOT_FOUND", 404, false},
		{CodeAlreadyExists, 6, "ALREADY_EXISTS", 409, false},
		{CodePermissionDenied, 7, "PERMISSION_DENIED", 403, false},
		{CodeResourceExhausted, 8, "RESOURCE_EXHAUSTED", 429, false},
		{CodeFailedPrecondition, 9, "FAILED_PRECONDITION", 400, false},
		{CodeAborted, 10, "ABORTED", 409, false},
		{CodeOutOfRange, 11, "OUT_OF_RANGE", 400, false},
		{CodeUnimplemented, 12, "UNIMPLEMENTED", 501, false},
		{CodeInternal, 13, "INTERNAL", 500, true},
		{CodeUnavailable, 14, "UNAVAILABLE", 503, false},
		{CodeDataLoss, 15, "DATA_LOSS", 500, true},
		{CodeUnauthenticated, 16, "UNAUTHENTICATED", 401, false},
	}

	if len(tests) != len(codes) {
		t.Fatalf("got %d test cases for %d codes", len(tests), len(codes))
	}

	for _, tt := range tests {
		t.Run(tt.wantName, func(t *testing.T) {
			if got := int32(tt.code); got != tt.wantValue {
				t.Errorf("value = %d, want %d", got, tt.wantValue)
			}
			if got := tt.code.String(); got != tt.wantName {
				t.Errorf("String() = %q, want %q", got, tt.wantName)
			}
			if got := tt.code.HTTPStatus(); got != tt.wantStatus {
				t.Errorf("HTTPStatus() = %d, want %d", got, tt.wantStatus)
			}
			if got := tt.code.private(); got != tt.wantPrivate {
				t.Errorf("private() = %t, want %t", got, tt.wantPrivate)
			}
			if got := tt.code.normalized(); got != tt.code {
				t.Errorf("normalized() = %d, want %d", got, tt.code)
			}
			if tt.code.DefaultMessage() == "" {
				t.Error("DefaultMessage() is empty")
			}
		})
	}
}

func TestCodeOutOfRange(t *testing.T) {
	tests := []struct {
		name string
		code Code
	}{
		{"negative", -1},
		{"one past last", CodeUnauthenticated + 1},
		{"min int32", math.MinInt32},
		{"max int32", math.MaxInt32},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.code.normalized(); got != CodeUnknown {
				t.Errorf("normalized() = %d, want %d", got, CodeUnknown)
			}
			if got, want := tt.code.String(), "UNKNOWN"; got != want {
				t.Errorf("String() = %q, want %q", got, want)
			}
			if got, want := tt.code.HTTPStatus(), 500; got != want {
				t.Errorf("HTTPStatus() = %d, want %d", got, want)
			}
			if got, want := tt.code.DefaultMessage(), CodeUnknown.DefaultMessage(); got != want {
				t.Errorf("DefaultMessage() = %q, want %q", got, want)
			}
			if !tt.code.private() {
				t.Error("private() = false, want true")
			}
		})
	}
}
