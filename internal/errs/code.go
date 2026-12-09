package errs

// Code represents a canonical google.rpc.Code error code.
// https://github.com/googleapis/googleapis/blob/master/google/rpc/code.proto
type Code int32

// Canonical google.rpc.Code error codes.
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

// codes maps each Code to its canonical string name and default message.
var codes = [...]struct {
	name    string
	message string
}{
	CodeOK:                 {"OK", "The operation completed successfully."},
	CodeCancelled:          {"CANCELLED", "The operation was cancelled."},
	CodeUnknown:            {"UNKNOWN", "An unknown error occurred."},
	CodeInvalidArgument:    {"INVALID_ARGUMENT", "The client specified an invalid argument."},
	CodeDeadlineExceeded:   {"DEADLINE_EXCEEDED", "The deadline expired before the operation could complete."},
	CodeNotFound:           {"NOT_FOUND", "The requested resource was not found."},
	CodeAlreadyExists:      {"ALREADY_EXISTS", "The resource already exists."},
	CodePermissionDenied:   {"PERMISSION_DENIED", "The caller does not have permission to perform this operation."},
	CodeResourceExhausted:  {"RESOURCE_EXHAUSTED", "A resource limit or quota has been exceeded."},
	CodeFailedPrecondition: {"FAILED_PRECONDITION", "The system is not in the state required for this operation."},
	CodeAborted:            {"ABORTED", "The operation was aborted."},
	CodeOutOfRange:         {"OUT_OF_RANGE", "The operation was attempted past the valid range."},
	CodeUnimplemented:      {"UNIMPLEMENTED", "The operation is not implemented."},
	CodeInternal:           {"INTERNAL", "An internal error occurred."},
	CodeUnavailable:        {"UNAVAILABLE", "The service is currently unavailable. Please try again later."},
	CodeDataLoss:           {"DATA_LOSS", "Unrecoverable data loss or corruption occurred."},
	CodeUnauthenticated:    {"UNAUTHENTICATED", "The request does not have valid authentication credentials."},
}

// String returns the canonical name, such as "NOT_FOUND".
// Out of range values report "UNKNOWN".
func (c Code) String() string { return codes[c.normalized()].name }

// DefaultMessage returns a generic message for c.
// Out of range values report the default UNKNOWN message.
func (c Code) DefaultMessage() string { return codes[c.normalized()].message }

// private reports whether errors are client safe or need redaction.
func (c Code) private() bool {
	c = c.normalized()
	return c == CodeInternal || c == CodeUnknown || c == CodeDataLoss
}

// normalized maps out of range values to CodeUnknown.
func (c Code) normalized() Code {
	if c < 0 || int(c) >= len(codes) {
		return CodeUnknown
	}
	return c
}
