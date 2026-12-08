// Package errs provides structured errors that follow the Google AIP-193
// error model (https://google.aip.dev/193).
//
// Errors are immutable. Constructors and With* methods never modify their
// receiver or retain caller-owned maps and slices, so package-level sentinels
// are safe to share across goroutines and to derive from:
//
//	var ErrUserNotFound = errs.MustNew(errs.CodeNotFound, "USER_NOT_FOUND", "")
//
//	err := ErrUserNotFound.WithCause(dbErr).WithMetadata(map[string]string{"user_id": id})
//	errors.Is(err, ErrUserNotFound) // true
//
// Response aliases the Error's immutable internals so formatting allocates only the envelope and details slice.
// Consumers that need to mutate a response should build a new one.
//
// Never return a nil *Error through an error interface; return a literal nil.
// Messages and details are client-visible for non-private codes. Developers must never put internals there. That is the contract that makes redaction-by-code sufficient.
// Identity is code plus reason. Sentinels with the default reason (empty, so the code name) match every error that also uses the default reason for that code. Give sentinels explicit reasons.
// With cannot clear fields. A zero value means "unchanged".
// The first *Error in a chain wins. From and As ignore any *Error deeper in the chain.
// Typed nil. Never return a nil *Error through an error interface.
package errs
