// Package errs provides structured, transport independent errors that follow
// the Google AIP-193 error model (https://google.aip.dev/193).
//
// An [Error] serves two audiences. Operators need everything, including the
// underlying cause. Clients need a stable, machine-readable answer that leaks
// nothing. This package keeps both in one value and separates them at a single
// point, the [Formatter].
//
// # Quick start
//
// Declare sentinels once, derive request-specific errors from them, and convert
// to a client-safe [Status] at the edge of your service:
//
//	var ErrUserNotFound = errs.NotFound("USER_NOT_FOUND", "User not found.")
//
//	func getUser(id string) error {
//		u, err := store.Get(id)
//		if err != nil {
//			return ErrUserNotFound.
//				WithCause(err).
//				WithMetadata(map[string]string{"userId": id})
//		}
//		...
//	}
//
//	formatter, err := errs.NewFormatter("api.example.com")
//	if err != nil {
//		return err
//	}
//	status := formatter.Format(errs.From(err), requestID)
//
// # Anatomy of an error
//
//   - Code: one of the canonical google.rpc codes, such as [CodeNotFound].
//   - Reason: a stable UPPER_SNAKE_CASE identifier that clients can branch on.
//   - Message: a human-readable description.
//   - Metadata: string key-value context, sent in [ErrorInfo].
//   - Details: typed payloads, such as [BadRequest] or [QuotaFailure].
//   - Retry delay: how long a client should wait before retrying.
//   - Cause: the underlying error. It is logged and never sent to clients.
//
// # Declaring and deriving errors
//
// Declare errors as package-level sentinels with [New] or a per-code shorthand
// such as [NotFound] or [Unavailable]. An empty reason defaults to the code
// name, and an empty message to the code's default message.
//
// Derive request-specific errors from a sentinel. The sentinel is not modified,
// and the result still matches it with [errors.Is]:
//
//	err := ErrUserNotFound.WithCause(dbErr)
//	errors.Is(err, ErrUserNotFound) // true
//
// [Error.With] sets several fields at once using a [Config]:
//
//	var ErrRateLimited = errs.ResourceExhausted("RATE_LIMITED", "Too many requests.")
//
//	err := ErrRateLimited.With(errs.Config{
//		RetryDelay: 30 * time.Second,
//		Cause:      limiterErr,
//	})
//
// Report field-level validation failures with one [BadRequest] detail:
//
//	err := ErrInvalidProfile.WithDetails(errs.NewBadRequest(
//		errs.NewFieldViolation("displayName", "Must not be empty.", "REQUIRED"),
//	))
//
// # Sending errors to clients
//
// Normalize any error with [From], then convert it with [Formatter.Format]. From
// returns the first *Error in the chain if there is one. Otherwise it maps
// [context.Canceled] to CANCELLED, [context.DeadlineExceeded] to
// DEADLINE_EXCEEDED, and anything else to INTERNAL, keeping the original error
// as the cause.
//
// The resulting [Status] is protocol-neutral. Each transport maps it to its own
// wire format, such as the AIP-193 JSON envelope for HTTP, and chooses its own
// code-to-status mapping.
//
// [NewFormatter] requires a non-empty domain, typically the service's DNS name,
// and returns [ErrEmptyDomain] otherwise. A zero-value Formatter still works,
// but reports the placeholder domain "unconfigured.invalid" so that the
// misconfiguration is visible to clients rather than silently empty.
//
// # What clients can see
//
// Visibility depends on the code. INTERNAL, UNKNOWN and DATA_LOSS are private.
//
//	Field        Other codes    Private codes
//	Code         sent           sent
//	Reason       sent           replaced with the code name
//	Message      sent           replaced with the code's default
//	Metadata     sent           withheld
//	Details      sent           withheld
//	Retry delay  sent           sent
//	Cause        never sent     never sent
//
// A nil *Error is formatted as UNKNOWN, never as success.
//
// This makes one rule for developers: never put internal information in the
// reason, message, metadata or details of a non-private error. Put it in the
// cause. Redaction by code is only sufficient if this rule is followed. For the
// same reason, the string returned by [Error.Error] includes the cause and must
// not be sent to clients.
//
// # How details are formatted
//
// The Formatter builds the detail list in a fixed order: [ErrorInfo], then
// [RetryInfo] if the error has a retry delay, then [RequestInfo] if a request ID
// was given, then the error's own details.
//
// ErrorInfo, RetryInfo and RequestInfo are owned by the Formatter. Any attached
// to an Error are ignored, so set retry timing with the retry delay. Of the
// remaining details:
//
//   - [DebugInfo] is never sent, whatever the code.
//   - Details with nothing to report, such as a [BadRequest] without field
//     violations, are dropped.
//   - Only the first non-empty detail of each type is sent, so put all field
//     violations in one BadRequest instead of attaching several.
//
// # Logging
//
// *Error implements [slog.LogValuer] and logs as a structured group that
// includes the cause and all details:
//
//	slog.Error("request failed", "error", appErr)
//
// This applies when the value logged is the *Error itself. If it is wrapped by
// another error, use [As] to extract it, and log the wrapper's text separately
// if you need that context.
//
// # Concurrency
//
// An Error is immutable, so sentinels can be shared freely across goroutines.
// A Formatter is also immutable and safe for concurrent use. A [Status] is
// read-only and may share memory with the Error it was built from, so do not
// modify its details or metadata.
//
// # Design decisions
//
// Immutability. Fields are unexported, and With returns a copy. Maps and slices
// are copied on the way in and by the accessors, so one request's data cannot
// leak into a shared sentinel or into another request.
//
// Identity is code plus reason. [errors.Is] ignores message, metadata, details
// and cause, so a derived error still matches its sentinel. Give each sentinel
// an explicit reason: those that omit it use the code name, and therefore match
// every other default-reason error with the same code.
//
// Panics for programmer errors only. New panics on an invalid code or reason,
// which can only be fixed by changing code, so it belongs in package-level
// declarations. Do not pass runtime input to it. [NewFormatter] returns an
// error instead, because its domain usually comes from configuration.
//
// Sealed details. Only this package defines [Detail] types, which lets it copy
// them safely and decide which ones clients may receive.
//
// Transport independence. The Formatter decides what is visible and transports
// decide how it is encoded, so redaction rules are not repeated per protocol.
// The package does not import net/http.
//
// Shared internals. A Status reuses the Error's details and metadata instead of
// deep-copying them on every response.
//
// # Pitfalls
//
// Typed nil. A nil *Error stored in an error interface is not equal to nil.
// Declare return types as error and return a literal nil:
//
//	func find() error {
//		var e *errs.Error // nil
//		return e          // wrong: the caller sees err != nil
//	}
//
// Clearing fields. Zero values in a [Config] mean "unchanged", so With cannot
// reset a message, metadata, details or cause. Start from a different sentinel.
//
// Invalid metadata keys. Keys must be 2 to 64 characters, start with a
// lowercase letter, and contain only letters, digits, '-' or '_'. Others are
// dropped silently.
//
// Nested errors. As and From use only the first *Error in a chain, so the
// outermost one determines the response. errors.Is still searches the whole
// chain, including causes.
package errs
