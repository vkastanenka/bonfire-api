package httpio

import (
	"net/http"

	"bonfire-api/internal/errs"
)

// statusClientClosedRequest is nginx's non-standard 499, which AIP-193 maps
// CANCELLED to. net/http has no constant for it.
const statusClientClosedRequest = 499

// httpStatus maps a canonical code to its HTTP status, following the mapping
// in google/rpc/code.proto and AIP-193.
func httpStatus(c errs.Code) int {
	switch c {
	case errs.CodeOK:
		return http.StatusOK
	case errs.CodeCancelled:
		return statusClientClosedRequest
	case errs.CodeInvalidArgument, errs.CodeFailedPrecondition, errs.CodeOutOfRange:
		return http.StatusBadRequest
	case errs.CodeUnauthenticated:
		return http.StatusUnauthorized
	case errs.CodePermissionDenied:
		return http.StatusForbidden
	case errs.CodeNotFound:
		return http.StatusNotFound
	case errs.CodeAlreadyExists, errs.CodeAborted:
		return http.StatusConflict
	case errs.CodeResourceExhausted:
		return http.StatusTooManyRequests
	case errs.CodeUnimplemented:
		return http.StatusNotImplemented
	case errs.CodeUnavailable:
		return http.StatusServiceUnavailable
	case errs.CodeDeadlineExceeded:
		return http.StatusGatewayTimeout
	default: // UNKNOWN, INTERNAL, DATA_LOSS
		return http.StatusInternalServerError
	}
}
