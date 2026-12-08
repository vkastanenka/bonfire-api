package errs

import "testing"

func TestCode(t *testing.T) {
	tests := []struct {
		code       Code
		name       string
		httpStatus int
	}{
		{CodeOK, "OK", 200},
		{CodeCancelled, "CANCELLED", 499},
		{CodeUnknown, "UNKNOWN", 500},
		{CodeInvalidArgument, "INVALID_ARGUMENT", 400},
		{CodeDeadlineExceeded, "DEADLINE_EXCEEDED", 504},
		{CodeNotFound, "NOT_FOUND", 404},
		{CodeAlreadyExists, "ALREADY_EXISTS", 409},
		{CodePermissionDenied, "PERMISSION_DENIED", 403},
		{CodeResourceExhausted, "RESOURCE_EXHAUSTED", 429},
		{CodeFailedPrecondition, "FAILED_PRECONDITION", 400},
		{CodeAborted, "ABORTED", 409},
		{CodeOutOfRange, "OUT_OF_RANGE", 400},
		{CodeUnimplemented, "UNIMPLEMENTED", 501},
		{CodeInternal, "INTERNAL", 500},
		{CodeUnavailable, "UNAVAILABLE", 503},
		{CodeDataLoss, "DATA_LOSS", 500},
		{CodeUnauthenticated, "UNAUTHENTICATED", 401},
	}

	if len(tests) != int(codeMax) {
		t.Fatalf("got %d test cases, want %d", len(tests), codeMax)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.code.Name(); got != tt.name {
				t.Errorf("Name() = %q, want %q", got, tt.name)
			}
			if got := tt.code.HTTPStatus(); got != tt.httpStatus {
				t.Errorf("HTTPStatus() = %d, want %d", got, tt.httpStatus)
			}
			if tt.code.Message() == "" {
				t.Error("Message() is empty")
			}
		})
	}
}

func TestCodeInvalid(t *testing.T) {
	for _, code := range []Code{-1, codeMax, 999} {
		if code.IsValid() {
			t.Errorf("Code(%d).IsValid() = true, want false", code)
		}
		if got := code.Name(); got != "UNKNOWN" {
			t.Errorf("Code(%d).Name() = %q, want UNKNOWN", code, got)
		}
		if got := code.HTTPStatus(); got != 500 {
			t.Errorf("Code(%d).HTTPStatus() = %d, want 500", code, got)
		}
		if got, want := code.Message(), CodeUnknown.Message(); got != want {
			t.Errorf("Code(%d).Message() = %q, want %q", code, got, want)
		}
	}
}
