package errs_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"bonfire-api/internal/errs"
)

// Derive a request-specific error from a sentinel. The sentinel is not
// modified, and the derived error still matches it.
func ExampleError_With() {
	ErrRateLimited := errs.ResourceExhausted("RATE_LIMITED", "Too many requests.")

	err := ErrRateLimited.With(errs.Config{
		RetryDelay: 30 * time.Second,
		Cause:      errors.New("limiter full"),
	})

	fmt.Println(errors.Is(err, ErrRateLimited))
	fmt.Println(err.RetryDelay())
	fmt.Println(ErrRateLimited.RetryDelay()) // the sentinel is unchanged
	fmt.Println(err)
	// Output:
	// true
	// 30s
	// 0s
	// RESOURCE_EXHAUSTED (RATE_LIMITED): Too many requests.: limiter full
}

// Format converts an error into the client-safe Status. ErrorInfo comes first,
// followed by RequestInfo and the error's own details.
func ExampleFormatter_Format() {
	formatter, err := errs.NewFormatter("api.example.com")
	if err != nil {
		fmt.Println(err)
		return
	}

	e := errs.InvalidArgument("INVALID_PROFILE", "Profile is invalid.", errs.Config{
		Details: []errs.Detail{
			errs.NewBadRequest(errs.NewFieldViolation("displayName", "Must not be empty.", "REQUIRED")),
		},
	})

	status := formatter.Format(e, "req-123")
	fmt.Println(status.Code, status.Message)

	info := status.Details[0].(errs.ErrorInfo)
	fmt.Println(info.Reason, info.Domain)

	for _, d := range status.Details {
		fmt.Println(strings.TrimPrefix(d.TypeURL(), "type.googleapis.com/google.rpc."))
	}
	// Output:
	// INVALID_ARGUMENT Profile is invalid.
	// INVALID_PROFILE api.example.com
	// ErrorInfo
	// RequestInfo
	// BadRequest
}

// Private codes (INTERNAL, UNKNOWN and DATA_LOSS) never expose their reason,
// message, metadata, details or cause to clients.
func ExampleFormatter_Format_private() {
	formatter, err := errs.NewFormatter("api.example.com")
	if err != nil {
		fmt.Println(err)
		return
	}

	e := errs.Internal("DB_CONN_FAILED", "Could not reach the database.", errs.Config{
		Cause:    errors.New("dial tcp 10.0.0.5:5432: connection refused"),
		Metadata: map[string]string{"host": "10.0.0.5"},
	})

	status := formatter.Format(e, "req-456")
	fmt.Println(status.Code, status.Message)

	info := status.Details[0].(errs.ErrorInfo)
	fmt.Println(info.Reason, len(info.Metadata))
	fmt.Println(len(status.Details)) // ErrorInfo and RequestInfo only
	// Output:
	// INTERNAL An internal error occurred.
	// INTERNAL 0
	// 2
}

// From normalizes any error into an *Error. An existing *Error in the chain is
// preserved, context errors map to their canonical codes, and anything else
// becomes INTERNAL with the original error kept as the cause.
func ExampleFrom() {
	notFound := errs.NotFound("USER_NOT_FOUND", "User not found.")
	wrapped := fmt.Errorf("load user: %w", notFound)
	fmt.Println(errs.From(wrapped) == notFound)

	fmt.Println(errs.From(context.DeadlineExceeded).Code())

	plain := errs.From(errors.New("boom"))
	fmt.Println(plain.Code(), errors.Unwrap(plain))

	fmt.Println(errs.From(nil) == nil)
	// Output:
	// true
	// DEADLINE_EXCEEDED
	// INTERNAL boom
	// true
}
