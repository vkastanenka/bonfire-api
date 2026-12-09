package errs

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"strconv"
	"time"
)

// Error is an immutable error following the Google AIP-193 error protocol
// https://google.aip.dev/193
type Error struct {
	code       Code
	reason     string
	message    string
	details    []Detail
	metadata   map[string]string
	retryDelay time.Duration
	cause      error
}

// Compile-time proof that *Error implements error and slog.LogValuer.
var (
	_ error          = (*Error)(nil)
	_ slog.LogValuer = (*Error)(nil)
)

// Config holds optional fields applied in order by New and Error.With; zero
// fields are ignored. Details are appended, Metadata is merged with invalid
// keys dropped, and RetryDelay and Cause override existing values.
//
// ErrorInfo, RetryInfo, and RequestInfo details are owned by Formatter
// and are dropped when formatting; use RetryDelay to set retry timing.
type Config struct {
	Details    []Detail
	Metadata   map[string]string
	RetryDelay time.Duration
	Cause      error
}

// New constructs a sentinel *Error, defaulting empty reason and message values
// and panicking on invalid codes or malformed AIP-193 reasons.
// Valid reason follows [A-Z][A-Z0-9_]+[A-Z0-9], 2..63 chars, no consecutive underscores.
func New(code Code, reason, message string, cfg ...Config) *Error {
	if code == CodeOK || code.normalized() != code {
		panic("errs: invalid code " + strconv.Itoa(int(code)))
	}
	if reason == "" {
		reason = code.String()
	} else if !validReason(reason) {
		panic("errs: invalid reason " + strconv.Quote(reason))
	}
	if message == "" {
		message = code.DefaultMessage()
	}
	e := &Error{code: code, reason: reason, message: message}
	e.apply(cfg)
	return e
}

// With returns a copy of e with cfg applied, or nil if e is nil.
func (e *Error) With(cfg ...Config) *Error {
	if e == nil {
		return nil
	}
	c := *e
	c.apply(cfg)
	return &c
}

// WithCause returns a copy of e with Cause set to err, or nil if e is nil.
func (e *Error) WithCause(err error) *Error { return e.With(Config{Cause: err}) }

// WithMetadata returns a copy of e with m merged into Metadata, or nil if e is nil.
func (e *Error) WithMetadata(m map[string]string) *Error { return e.With(Config{Metadata: m}) }

// WithDetails returns a copy of e with d appended to Details, or nil if e is nil.
func (e *Error) WithDetails(d ...Detail) *Error { return e.With(Config{Details: d}) }

// WithRetryDelay returns a copy of e with RetryDelay set to d, or nil if e is nil.
func (e *Error) WithRetryDelay(d time.Duration) *Error { return e.With(Config{RetryDelay: d}) }

// As extracts the first *Error in err's error chain using errors.As. It returns nil
// if err is nil or no non-nil *Error is present.
func As(err error) *Error {
	if err == nil {
		return nil
	}
	var appErr *Error
	if errors.As(err, &appErr) {
		return appErr
	}
	return nil
}

// From normalizes an arbitrary error into an *Error. It returns nil if err is
// nil, the existing *Error if one is in the chain, or a new *Error mapped from
// context errors (CANCELLED, DEADLINE_EXCEEDED) and otherwise INTERNAL, with
// err retained as the cause.
func From(err error) *Error {
	if err == nil {
		return nil
	}
	if appErr := As(err); appErr != nil {
		return appErr
	}
	code := CodeInternal
	switch {
	case errors.Is(err, context.Canceled):
		code = CodeCancelled
	case errors.Is(err, context.DeadlineExceeded):
		code = CodeDeadlineExceeded
	}
	return &Error{
		code:    code,
		reason:  code.String(),
		message: code.DefaultMessage(),
		cause:   err,
	}
}

// Code returns the normalized code. It returns CodeUnknown if e is nil or
// holds no code (the zero value), so an Error never reports OK.
func (e *Error) Code() Code {
	if e == nil || e.code.normalized() == CodeOK {
		return CodeUnknown
	}
	return e.code.normalized()
}

// Reason returns the error reason, defaulting to the code name when unset or empty.
func (e *Error) Reason() string {
	if e == nil || e.reason == "" {
		return e.Code().String()
	}
	return e.reason
}

// Message returns the error message, defaulting to the code's generic message
// when unset or empty.
func (e *Error) Message() string {
	if e == nil || e.message == "" {
		return e.Code().DefaultMessage()
	}
	return e.message
}

// RetryDelay returns the suggested retry delay, or 0 if e is nil or unset.
func (e *Error) RetryDelay() time.Duration {
	if e == nil {
		return 0
	}
	return e.retryDelay
}

// Details returns a deep copy of the detail payloads, or nil if there are none.
func (e *Error) Details() []Detail {
	if e == nil {
		return nil
	}
	return cloneDetails(nil, e.details)
}

// Metadata returns a copy of the metadata, or nil if there is none.
func (e *Error) Metadata() map[string]string {
	if e == nil || len(e.metadata) == 0 {
		return nil
	}
	return maps.Clone(e.metadata)
}

// Error implements the error interface with a readable summary.
// It may include internal causes and must not be sent to clients.
func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	code := e.Code().String()
	s := code
	if r := e.Reason(); r != code {
		s += " (" + r + ")"
	}
	s += ": " + e.Message()
	if e.cause != nil {
		s += ": " + e.cause.Error()
	}
	return s
}

// Unwrap returns the underlying cause, supporting errors.Is and errors.As.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// Is reports whether target is a non-nil *Error with the same code and reason.
// Message, metadata, details, and cause are not part of identity, so errors
// derived from a sentinel with With still match it.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	if e == nil || !ok || t == nil {
		return false
	}
	return e.Code() == t.Code() && e.Reason() == t.Reason()
}

// LogValue implements slog.LogValuer so *Error logs as a structured group.
func (e *Error) LogValue() slog.Value {
	if e == nil {
		return slog.StringValue("<nil>")
	}
	attrs := make([]slog.Attr, 0, 7)
	attrs = append(attrs,
		slog.String("code", e.Code().String()),
		slog.String("reason", e.Reason()),
		slog.String("message", e.Message()),
	)
	if len(e.metadata) > 0 {
		attrs = append(attrs, slog.Any("metadata", e.metadata))
	}
	if e.retryDelay > 0 {
		attrs = append(attrs, slog.Duration("retry_delay", e.retryDelay))
	}
	if len(e.details) > 0 {
		attrs = append(attrs, slog.Any("details", e.details))
	}
	if e.cause != nil {
		attrs = append(attrs, slog.String("cause", e.cause.Error()))
	}
	return slog.GroupValue(attrs...)
}

// Cancelled returns *Error with CodeCancelled.
func Cancelled(reason, message string, cfg ...Config) *Error {
	return New(CodeCancelled, reason, message, cfg...)
}

// Unknown returns *Error with CodeUnknown.
func Unknown(reason, message string, cfg ...Config) *Error {
	return New(CodeUnknown, reason, message, cfg...)
}

// InvalidArgument returns *Error with CodeInvalidArgument.
func InvalidArgument(reason, message string, cfg ...Config) *Error {
	return New(CodeInvalidArgument, reason, message, cfg...)
}

// DeadlineExceeded returns *Error with CodeDeadlineExceeded.
func DeadlineExceeded(reason, message string, cfg ...Config) *Error {
	return New(CodeDeadlineExceeded, reason, message, cfg...)
}

// NotFound returns *Error with CodeNotFound.
func NotFound(reason, message string, cfg ...Config) *Error {
	return New(CodeNotFound, reason, message, cfg...)
}

// AlreadyExists returns *Error with CodeAlreadyExists.
func AlreadyExists(reason, message string, cfg ...Config) *Error {
	return New(CodeAlreadyExists, reason, message, cfg...)
}

// PermissionDenied returns *Error with CodePermissionDenied.
func PermissionDenied(reason, message string, cfg ...Config) *Error {
	return New(CodePermissionDenied, reason, message, cfg...)
}

// ResourceExhausted returns *Error with CodeResourceExhausted.
func ResourceExhausted(reason, message string, cfg ...Config) *Error {
	return New(CodeResourceExhausted, reason, message, cfg...)
}

// FailedPrecondition returns *Error with CodeFailedPrecondition.
func FailedPrecondition(reason, message string, cfg ...Config) *Error {
	return New(CodeFailedPrecondition, reason, message, cfg...)
}

// Aborted returns *Error with CodeAborted.
func Aborted(reason, message string, cfg ...Config) *Error {
	return New(CodeAborted, reason, message, cfg...)
}

// OutOfRange returns *Error with CodeOutOfRange.
func OutOfRange(reason, message string, cfg ...Config) *Error {
	return New(CodeOutOfRange, reason, message, cfg...)
}

// Unimplemented returns *Error with CodeUnimplemented.
func Unimplemented(reason, message string, cfg ...Config) *Error {
	return New(CodeUnimplemented, reason, message, cfg...)
}

// Internal returns *Error with CodeInternal.
func Internal(reason, message string, cfg ...Config) *Error {
	return New(CodeInternal, reason, message, cfg...)
}

// Unavailable returns *Error with CodeUnavailable.
func Unavailable(reason, message string, cfg ...Config) *Error {
	return New(CodeUnavailable, reason, message, cfg...)
}

// DataLoss returns *Error with CodeDataLoss.
func DataLoss(reason, message string, cfg ...Config) *Error {
	return New(CodeDataLoss, reason, message, cfg...)
}

// Unauthenticated returns *Error with CodeUnauthenticated.
func Unauthenticated(reason, message string, cfg ...Config) *Error {
	return New(CodeUnauthenticated, reason, message, cfg...)
}

// apply applies each non zero Config field in cfgs to e in place.
func (e *Error) apply(cfgs []Config) {
	for _, c := range cfgs {
		if len(c.Details) > 0 {
			e.details = cloneDetails(e.details, c.Details)
		}
		if len(c.Metadata) > 0 {
			e.metadata = cloneMetadata(e.metadata, c.Metadata)
		}
		if c.RetryDelay != 0 {
			e.retryDelay = max(c.RetryDelay, 0)
		}
		if c.Cause != nil {
			e.cause = c.Cause
		}
	}
}

// cloneDetails returns a slice combining base and cloned non nil extra details, or nil if empty.
func cloneDetails(base, extra []Detail) []Detail {
	out := make([]Detail, 0, len(base)+len(extra))
	for _, d := range base {
		if d != nil {
			out = append(out, d)
		}
	}
	for _, d := range extra {
		if d != nil {
			out = append(out, d.clone())
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// cloneMetadata returns a map copying base and valid extra entries, or nil if empty.
func cloneMetadata(base, extra map[string]string) map[string]string {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	out := make(map[string]string, len(base)+len(extra))
	maps.Copy(out, base)
	for k, v := range extra {
		if validMetadataKey(k) {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// validReason checks that s matches [A-Z][A-Z0-9_]+[A-Z0-9] within 2..63
// characters without consecutive underscores.
func validReason(s string) bool {
	if len(s) < 2 || len(s) > 63 {
		return false
	}
	if !isUpperASCII(s[0]) || !isUpperAlnumASCII(s[len(s)-1]) {
		return false
	}
	for i := 1; i < len(s)-1; i++ {
		c := s[i]
		if c == '_' {
			if s[i-1] == '_' {
				return false
			}
			continue
		}
		if !isUpperAlnumASCII(c) {
			return false
		}
	}
	return true
}

// validMetadataKey checks that k is 2..64 characters and matches
// [a-z][a-zA-Z0-9-_]+.
func validMetadataKey(k string) bool {
	if len(k) < 2 || len(k) > 64 {
		return false
	}
	if !isLowerASCII(k[0]) {
		return false
	}
	for i := 1; i < len(k); i++ {
		c := k[i]
		if !isAlnumASCII(c) && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// isLowerASCII reports whether c is an ASCII lowercase letter.
func isLowerASCII(c byte) bool { return c >= 'a' && c <= 'z' }

// isUpperASCII reports whether c is an ASCII uppercase letter.
func isUpperASCII(c byte) bool { return c >= 'A' && c <= 'Z' }

// isAlnumASCII reports whether c is an ASCII letter or digit.
func isAlnumASCII(c byte) bool { return isLowerASCII(c) || isUpperASCII(c) || (c >= '0' && c <= '9') }

// isUpperAlnumASCII reports whether c is an ASCII uppercase letter or digit.
func isUpperAlnumASCII(c byte) bool { return isUpperASCII(c) || (c >= '0' && c <= '9') }
