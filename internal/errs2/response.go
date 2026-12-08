package errs

import "errors"

// ErrEmptyDomain is returned by NewResponseFormatter for an empty domain.
var ErrEmptyDomain = errors.New("errs: response formatter domain must not be empty")

// unsetDomain is used when a zero-value ResponseFormatter is used, so the
// misconfiguration is visible in responses instead of emitting an empty domain.
const unsetDomain = "unconfigured.invalid"

// Status is the JSON form of google.rpc.Status. Code holds the HTTP status
// code, as AIP-193 specifies for the HTTP/JSON mapping.
type Status struct {
	Code    int      `json:"code"`
	Message string   `json:"message"`
	Status  string   `json:"status"`
	Details []Detail `json:"details,omitempty"`
}

// Response is the AIP-193 HTTP/JSON error envelope.
//
// A Response aliases the immutable internals of the Error it was built from
// (details, metadata), so formatting allocates only the envelope and a details
// slice rather than deep-copying. Treat it as read-only: serialize it, but do
// not modify its fields or the values reachable from them. Consumers that need
// to alter a response should build a new one.
type Response struct {
	Error Status `json:"error"`
}

// StatusCode returns the HTTP status code carried by the envelope.
func (r Response) StatusCode() int { return r.Error.Code }

// ResponseFormatter converts errors into client-safe AIP-193 responses. It is
// immutable and safe for concurrent use. Construct it with
// NewResponseFormatter or MustNewResponseFormatter.
type ResponseFormatter struct {
	domain string
}

// NewResponseFormatter returns a formatter whose ErrorInfo details carry
// domain, which AIP-193 requires: typically the service's DNS name such as
// "example.googleapis.com".
func NewResponseFormatter(domain string) (ResponseFormatter, error) {
	if domain == "" {
		return ResponseFormatter{}, ErrEmptyDomain
	}
	return ResponseFormatter{domain: domain}, nil
}

// MustNewResponseFormatter is like NewResponseFormatter but panics on an empty
// domain. It is intended for package-level and startup configuration.
func MustNewResponseFormatter(domain string) ResponseFormatter {
	f, err := NewResponseFormatter(domain)
	if err != nil {
		panic(err)
	}
	return f
}

// Domain returns the ErrorInfo domain.
func (f ResponseFormatter) Domain() string {
	if f.domain == "" {
		return unsetDomain
	}
	return f.domain
}

// Format converts e into an AIP-193 Response. Callers normalize arbitrary
// errors first with From. A nil e is formatted as an UNKNOWN error rather than
// as success.
//
// For private codes (INTERNAL, UNKNOWN, DATA_LOSS) the message is replaced
// with the code's default, and metadata and custom details are withheld.
// DebugInfo, and any detail that is not client-safe, is never included.
func (f ResponseFormatter) Format(e *Error, requestID string) Response {
	code := e.Code()
	private := code.private()

	message := e.Message()
	if private {
		message = code.DefaultMessage()
	}

	return Response{
		Error: Status{
			Code:    code.HTTPStatus(),
			Message: message,
			Status:  code.String(),
			Details: f.buildDetails(e, requestID, private),
		},
	}
}

// buildDetails assembles the details with ErrorInfo first, followed by
// optional RetryInfo and RequestInfo, then client-safe error details, keeping
// only the first detail of each type.
//
// ErrorInfo, RetryInfo, and RequestInfo are owned by the formatter: they are
// derived from the error's reason, its retry delay, and the request ID, so
// details of those types attached to the error are always skipped. This keeps
// Error.RetryDelay the single source of truth for retry timing. Remaining
// details were deep-copied and stamped on ingestion, so they are shared here
// rather than copied.
func (f ResponseFormatter) buildDetails(e *Error, requestID string, private bool) []Detail {
	// A nil *Error is valid here: its accessors return zero values.
	var (
		stored   []Detail
		metadata map[string]string
	)
	retryDelay := e.RetryDelay()
	if e != nil {
		stored = e.details
		if !private {
			metadata = e.metadata
		}
	}

	out := make([]Detail, 0, len(stored)+3)

	out = append(out, ErrorInfo{
		Type:     DetailErrorInfo,
		Reason:   e.Reason(),
		Domain:   f.Domain(),
		Metadata: metadata,
	})
	if retryDelay > 0 {
		out = append(out, NewRetryInfo(retryDelay))
	}
	if requestID != "" {
		out = append(out, RequestInfo{Type: DetailRequestInfo, RequestID: requestID})
	}
	if private {
		return out
	}

	for _, d := range stored {
		url := d.TypeURL()
		if reserved(url) || !d.clientSafe() || hasType(out, url) {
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

// hasType reports whether ds contains a detail with the given type URL. A
// linear scan beats a map for the handful of detail types in play.
func hasType(ds []Detail, url string) bool {
	for _, d := range ds {
		if d.TypeURL() == url {
			return true
		}
	}
	return false
}
