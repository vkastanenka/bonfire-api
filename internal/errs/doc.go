// Package errs provides a structured application error modeled on gRPC's
// status: a canonical Code, a message, and typed details such as ErrorInfo,
// BadRequest, and RetryInfo.
//
// # Defining errors
//
// Construct a fresh *Error each time, with a stable reason that clients can
// switch on:
//
//	func ErrUserDisabled() *errs.Error {
//		return errs.PermissionDenied("User is disabled.").Reason("USER_DISABLED")
//	}
//
// Do not share an *Error in a package-level variable. Wrap, Detail, Reason,
// and Meta mutate the receiver.
//
// # Matching
//
// errors.Is reports whether two errors have the same Code and reason, so a
// freshly constructed ErrUserDisabled() matches any other instance. Use As to
// extract an *Error from a wrapped chain, and IsCode or IsNotFound to branch
// on the code alone.
//
// # Wrapping causes
//
// Wrap attaches an underlying error for logs and errors.Is/As. The cause is
// not serialized to clients.
//
// # Clients
//
// Reasons must match ^[A-Z][A-Z0-9_]+[A-Z0-9]$ (at most 63 characters);
// invalid reasons and metadata keys are ignored. Call SetDomain at startup so
// ErrorInfo carries your service's domain instead of the placeholder default.
package errs
