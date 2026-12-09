package errs

// ErrEmptyDomain is returned by NewFormatter for an empty domain.
var ErrEmptyDomain = Internal("ERRS_FORMATTER_DOMAIN_EMPTY", "Formatter domain must not be empty.")

// unsetDomain is used when a zero-value Formatter is used.
const unsetDomain = "unconfigured.invalid"

// Status is the client-safe view of an Error, independent of any transport. It
// mirrors google.rpc.Status: a canonical code, a message, and details. Each
// transport maps it to its own wire format. Treat it as read-only.
type Status struct {
	Code    Code
	Message string
	Details []Detail
}

// Formatter converts errors into client-safe Statuses. It is the single place
// that decides what a client may see.
type Formatter struct {
	domain string
}

// NewFormatter returns a Formatter whose ErrorInfo details carry domain,
// or ErrEmptyDomain if the provided domain is a zero value.
func NewFormatter(domain string) (Formatter, error) {
	if domain == "" {
		return Formatter{}, ErrEmptyDomain
	}
	return Formatter{domain: domain}, nil
}

// Domain returns the ErrorInfo domain, or unsetDomain default if domain
// is a zero value.
func (f Formatter) Domain() string {
	if f.domain == "" {
		return unsetDomain
	}
	return f.domain
}

// Format converts e into a Status. A nil e is formatted as UNKNOWN, never as
// success. For private codes (INTERNAL, UNKNOWN, DATA_LOSS) the message is
// replaced with the code's default, and metadata and custom details are
// withheld. Details that are not client safe are never included.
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

// buildDetails assembles the client facing details in a fixed order: ErrorInfo,
// then RetryInfo if e has a retry delay, then RequestInfo if requestID is set,
// then e's own details. Of e's details, only non-empty, client safe ones are
// kept, at most one per type, and types the formatter owns (ErrorInfo,
// RetryInfo, RequestInfo) are skipped.
//
// When private is true, ErrorInfo uses the code name as its reason and carries
// no metadata, and e's own details are omitted. RetryInfo and RequestInfo are
// still emitted. A nil e is treated as UNKNOWN, which is always private, so its
// fields are never accessed.
func (f Formatter) buildDetails(e *Error, requestID string, private bool) []Detail {
	var (
		reason   = e.Code().String()
		metadata map[string]string
		details  []Detail
	)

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
		if reserved(url) || !d.clientSafe() || d.empty() || hasType(out, url) {
			continue
		}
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
