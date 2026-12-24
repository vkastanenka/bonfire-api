package errs

import (
	"math"
	"testing"
)

func TestCode(t *testing.T) {
	tests := []struct {
		code        Code
		wantValue   int32
		wantName    string
		wantMessage string
		wantPrivate bool
	}{
		{CodeOK, 0, "OK", "The operation completed successfully.", false},
		{CodeCancelled, 1, "CANCELLED", "The operation was cancelled.", false},
		{CodeUnknown, 2, "UNKNOWN", "An unknown error occurred.", true},
		{CodeInvalidArgument, 3, "INVALID_ARGUMENT", "The client specified an invalid argument.", false},
		{CodeDeadlineExceeded, 4, "DEADLINE_EXCEEDED", "The deadline expired before the operation could complete.", false},
		{CodeNotFound, 5, "NOT_FOUND", "The requested resource was not found.", false},
		{CodeAlreadyExists, 6, "ALREADY_EXISTS", "The resource already exists.", false},
		{CodePermissionDenied, 7, "PERMISSION_DENIED", "The caller does not have permission to perform this operation.", false},
		{CodeResourceExhausted, 8, "RESOURCE_EXHAUSTED", "A resource limit or quota has been exceeded.", false},
		{CodeFailedPrecondition, 9, "FAILED_PRECONDITION", "The system is not in the state required for this operation.", false},
		{CodeAborted, 10, "ABORTED", "The operation was aborted.", false},
		{CodeOutOfRange, 11, "OUT_OF_RANGE", "The operation was attempted past the valid range.", false},
		{CodeUnimplemented, 12, "UNIMPLEMENTED", "The operation is not implemented.", false},
		{CodeInternal, 13, "INTERNAL", "An internal error occurred.", true},
		{CodeUnavailable, 14, "UNAVAILABLE", "The service is currently unavailable. Please try again later.", false},
		{CodeDataLoss, 15, "DATA_LOSS", "Unrecoverable data loss or corruption occurred.", true},
		{CodeUnauthenticated, 16, "UNAUTHENTICATED", "The request does not have valid authentication credentials.", false},
	}

	// Ensure every code value has a corresponding test case.
	if len(tests) != len(codes) {
		t.Fatalf("got %d test cases for %d codes", len(tests), len(codes))
	}

	for _, tt := range tests {
		t.Run(tt.wantName, func(t *testing.T) {
			// Ensure numeric value matches code.
			if got := int32(tt.code); got != tt.wantValue {
				t.Errorf("int32(code) = %d, want %d", got, tt.wantValue)
			}
			// Ensure String() returns name.
			if got := tt.code.String(); got != tt.wantName {
				t.Errorf("String() = %q, want %q", got, tt.wantName)
			}
			// Ensure DefaultMessage() returns default message.
			if got := tt.code.DefaultMessage(); got != tt.wantMessage {
				t.Errorf("DefaultMessage() = %q, want %q", got, tt.wantMessage)
			}
			// Ensure private() returns expected boolean.
			if got := tt.code.private(); got != tt.wantPrivate {
				t.Errorf("private() = %t, want %t", got, tt.wantPrivate)
			}
			// Ensure valid code normalizes to itself.
			if got := tt.code.normalized(); got != tt.code {
				t.Errorf("normalized() = %d, want %d", got, tt.code)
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
			// Ensure out of range code normalizes to CodeUnknown.
			if got := tt.code.normalized(); got != CodeUnknown {
				t.Errorf("normalized() = %d, want %d", got, CodeUnknown)
			}
			// Ensure out of range code String() returns "UNKNOWN".
			if got, want := tt.code.String(), "UNKNOWN"; got != want {
				t.Errorf("String() = %q, want %q", got, want)
			}
			// Ensure out of range code DefaultMessage() returns UNKNOWN default message.
			if got, want := tt.code.DefaultMessage(), "An unknown error occurred."; got != want {
				t.Errorf("DefaultMessage() = %q, want %q", got, want)
			}
			// Ensure out of range code is marked private.
			if !tt.code.private() {
				t.Error("private() = false, want true")
			}
		})
	}
}
