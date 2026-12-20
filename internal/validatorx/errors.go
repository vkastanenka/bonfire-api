package validatorx

import "bonfire-api/internal/errs"

var (
	// ErrValidationFailed is returned when a request has invalid fields.
	ErrValidationFailed = errs.InvalidArgument("VALIDATION_FAILED", "Validation failed.")

	// ErrValidationExecutionFailed means validation could not run at all.
	ErrValidationExecutionFailed = errs.Internal("VALIDATION_EXECUTION_FAILED", "Failed to execute struct validation.")
)
