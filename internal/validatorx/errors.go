package validatorx

import "bonfire-api/internal/errs"

var (
	// ErrValidationFailed is returned when a request has invalid fields. The
	// per-field problems are attached as an errs.BadRequest detail.
	ErrValidationFailed = errs.InvalidArgument("VALIDATION_FAILED", "Validation failed.")

	// ErrValidationExecutionFailed means validation could not run at all, which
	// is a programming error (for example validating nil or a non-struct).
	ErrValidationExecutionFailed = errs.Internal("VALIDATION_EXECUTION_FAILED", "Failed to execute struct validation.")
)
