package errs

// Code is a canonical error code. Its values are identical to google.rpc.Code.
// https://github.com/googleapis/googleapis/blob/master/google/rpc/code.proto
type Code int32

// Canonical codes. Values match google.rpc.Code.
const (
	CodeOK                 Code = 0
	CodeCancelled          Code = 1
	CodeUnknown            Code = 2
	CodeInvalidArgument    Code = 3
	CodeDeadlineExceeded   Code = 4
	CodeNotFound           Code = 5
	CodeAlreadyExists      Code = 6
	CodePermissionDenied   Code = 7
	CodeResourceExhausted  Code = 8
	CodeFailedPrecondition Code = 9
	CodeAborted            Code = 10
	CodeOutOfRange         Code = 11
	CodeUnimplemented      Code = 12
	CodeInternal           Code = 13
	CodeUnavailable        Code = 14
	CodeDataLoss           Code = 15
	CodeUnauthenticated    Code = 16
)

// The HTTP statuses follow the google.rpc.Code mapping documented in
// code.proto and AIP-193. 499 (client closed request) has no net/http constant.

var codes = [...]struct {
	name    string
	status  int
	message string
}{
	CodeOK:                 {"OK", 200, "The operation completed successfully."},
	CodeCancelled:          {"CANCELLED", 499, "The operation was cancelled."},
	CodeUnknown:            {"UNKNOWN", 500, "An unknown error occurred."},
	CodeInvalidArgument:    {"INVALID_ARGUMENT", 400, "The client specified an invalid argument."},
	CodeDeadlineExceeded:   {"DEADLINE_EXCEEDED", 504, "The deadline expired before the operation could complete."},
	CodeNotFound:           {"NOT_FOUND", 404, "The requested resource was not found."},
	CodeAlreadyExists:      {"ALREADY_EXISTS", 409, "The resource already exists."},
	CodePermissionDenied:   {"PERMISSION_DENIED", 403, "The caller does not have permission to perform this operation."},
	CodeResourceExhausted:  {"RESOURCE_EXHAUSTED", 429, "A resource limit or quota has been exceeded."},
	CodeFailedPrecondition: {"FAILED_PRECONDITION", 400, "The system is not in the state required for this operation."},
	CodeAborted:            {"ABORTED", 409, "The operation was aborted."},
	CodeOutOfRange:         {"OUT_OF_RANGE", 400, "The operation was attempted past the valid range."},
	CodeUnimplemented:      {"UNIMPLEMENTED", 501, "The operation is not implemented."},
	CodeInternal:           {"INTERNAL", 500, "An internal error occurred."},
	CodeUnavailable:        {"UNAVAILABLE", 503, "The service is currently unavailable. Please try again later."},
	CodeDataLoss:           {"DATA_LOSS", 500, "Unrecoverable data loss or corruption occurred."},
	CodeUnauthenticated:    {"UNAUTHENTICATED", 401, "The request does not have valid authentication credentials."},
}

// String returns the canonical name, such as "NOT_FOUND". Out-of-range
// values report "UNKNOWN".
func (c Code) String() string { return codes[c.normalized()].name }

// HTTPStatus returns the HTTP status mapped to c.
func (c Code) HTTPStatus() int { return codes[c.normalized()].status }

// DefaultMessage returns a generic, client-safe message for c.
func (c Code) DefaultMessage() string { return codes[c.normalized()].message }

// normalized maps out-of-range values to CodeUnknown.
func (c Code) normalized() Code {
	if c < 0 || int(c) >= len(codes) {
		return CodeUnknown
	}
	return c
}

// private reports whether errors with this code must be redacted.
func (c Code) private() bool {
	c = c.normalized()
	return c == CodeInternal || c == CodeUnknown || c == CodeDataLoss
}
