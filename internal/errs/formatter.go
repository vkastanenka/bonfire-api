package errs

import "errors"

// ErrEmptyDomain is returned by NewFormatter for an empty domain.
var ErrEmptyDomain = errors.New("errs: formatter domain must not be empty")

// unsetDomain is used when a zero-value Formatter is used, so the
// misconfiguration is visible to clients instead of emitting an empty domain.
const unsetDomain = "unconfigured.invalid"

// Status is the client-safe view of an Error, independent of any transport. It
// mirrors google.rpc.Status: a canonical code, a message, and details. Each
// transport maps it to its own wire format.
//
// A Status aliases the immutable internals of the Error it was built from
// (details, metadata). Treat it as read-only.
type Status struct {
	Code    Code
	Message string
	Details []Detail
}

// Formatter converts errors into client-safe Statuses. It is the single place
// that decides what a client may see, whatever the protocol. It is immutable
// and safe for concurrent use.
type Formatter struct {
	domain string
}

// NewFormatter returns a Formatter whose ErrorInfo details carry domain, which
// AIP-193 requires: typically the service's DNS name.
func NewFormatter(domain string) (Formatter, error) {
	if domain == "" {
		return Formatter{}, ErrEmptyDomain
	}
	return Formatter{domain: domain}, nil
}

// Domain returns the ErrorInfo domain.
func (f Formatter) Domain() string {
	if f.domain == "" {
		return unsetDomain
	}
	return f.domain
}

// Format converts e into a client-safe Status. Callers normalize arbitrary
// errors first with From. A nil e is formatted as UNKNOWN, never as success.
//
// For private codes (INTERNAL, UNKNOWN, DATA_LOSS) the message is replaced
// with the code's default, and metadata and custom details are withheld.
// DebugInfo, and any detail that is not client-safe, is never included.
func (f Formatter) Format(e *Error, requestID string) Status {
	code := e.Code()
	private := code.private()

	message := e.Message()
	if private {
		message = code.DefaultMessage()
	}

	return Status{
		Code:    code,
		Message: message,
		Details: f.buildDetails(e, requestID, private),
	}
}

// buildDetails assembles the details with ErrorInfo first, followed by
// optional RetryInfo and RequestInfo, then client-safe error details, keeping
// only the first detail of each type. If private is true, the reason is
// replaced with the code name, and metadata and custom details are withheld.
//
// ErrorInfo, RetryInfo, and RequestInfo are owned by the formatter: they are
// derived from the error's reason, its retry delay, and the request ID, so
// details of those types attached to the error are always skipped.
func (f Formatter) buildDetails(e *Error, requestID string, private bool) []Detail {
	var (
		reason   = e.Code().String()
		metadata map[string]string
		details  []Detail
	)
	// A nil e is UNKNOWN, which is private, so e is non-nil inside this block.
	if !private {
		reason = e.Reason()
		metadata = e.metadata
		details = e.details
	}

	out := make([]Detail, 0, len(details)+3)
	out = append(out, ErrorInfo{
		Type:     DetailErrorInfo,
		Reason:   reason,
		Domain:   f.Domain(),
		Metadata: metadata,
	})
	if d := e.RetryDelay(); d > 0 {
		out = append(out, NewRetryInfo(d))
	}
	if requestID != "" {
		out = append(out, NewRequestInfo(requestID, ""))
	}

	for _, d := range details {
		url := d.TypeURL()
		if reserved(url) || !d.clientSafe() || hasType(out, url) {
			continue
		}
		// TODO: Ensure details with empty arrays like BadRequest and PreconditionFailure are omitted
		out = append(out, d)
	}
	return out
}

// reserved reports whether the formatter alone supplies details of this type.
func reserved(url string) bool {
	return url == DetailErrorInfo || url == DetailRetryInfo || url == DetailRequestInfo
}

// hasType reports whether ds contains a detail with the given type URL.
func hasType(ds []Detail, url string) bool {
	for _, d := range ds {
		if d.TypeURL() == url {
			return true
		}
	}
	return false
}
