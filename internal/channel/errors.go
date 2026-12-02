package channel

import "bonfire-api/internal/pkg/errs"

func ErrIDInvalid() *errs.Error {
	return errs.InvalidArgument("Invalid ID format.").
		FieldViolation("id", "Invalid ID.", "ID_INVALID")
}
