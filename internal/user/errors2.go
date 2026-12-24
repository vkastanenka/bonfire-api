package user

// const (
// 	ErrReasonJSONMarshalFailed                = "JSON_MARSHAL_FAILED"
// 	ErrReasonPasswordInvalid                  = "PASSWORD_INVALID"
// 	ErrReasonPasswordMismatch                 = "PASSWORD_MISMATCH"
// 	ErrReasonPreferredPresenceInvalid         = "PREFERRED_PRESENCE_INVALID"
// 	ErrReasonPreferredPresenceDurationInvalid = "PREFERRED_PRESENCE_DURATION_INVALID"
// 	ErrReasonPayloadRequired                  = "USER_PAYLOAD_REQUIRED"
// 	ErrReasonUserDisabled                     = "USER_DISABLED"
// 	ErrReasonUserDeleted                      = "USER_DELETED"
// 	ErrReasonUserScheduledDeletion            = "USER_SCHEDULED_DELETION"
// )

// func ErrPasswordMismatch() *errs.Error {
// 	return errs.InvalidArgument("Passwords must match.").
// 		Reason("PASSWORD_MISMATCH").
// 		FieldViolation("currentPassword", "Passwords do not match.", "PASSWORD_MISMATCH")
// }

// func ErrPreferredPresenceInvalid() *errs.Error {
// 	return errs.InvalidArgument("Preferred presence invalid.").
// 		Reason(ErrReasonPreferredPresenceDurationInvalid).
// 		FieldViolation("preferredPresence", "Invalid value.", "VALUE_INVALID")
// }

// func ErrPreferredPresenceDurationInvalid() *errs.Error {
// 	return errs.InvalidArgument("Preferred presence duration is invalid.").
// 		Reason(ErrReasonPreferredPresenceDurationInvalid).
// 		FieldViolation("preferredPresenceDuration", "Invalid value.", "VALUE_INVALID")
// }

// func ErrPayloadRequired() *errs.Error {
// 	return errs.Internal("User payload required.").
// 		Reason(ErrReasonPayloadRequired)
// }

// func ErrJSONMarshalFailed() *errs.Error {
// 	return errs.Internal("Failed to marshal json payload.").
// 		Reason(ErrReasonJSONMarshalFailed)
// }

// func ErrUserDisabled() *errs.Error {
// 	return errs.FailedPrecondition("User account is disabled.").
// 		Reason(ErrReasonUserDisabled)
// }

// func ErrUserDeleted() *errs.Error {
// 	return errs.FailedPrecondition("User account is deleted.").
// 		Reason(ErrReasonUserDeleted)
// }

// func ErrUserScheduledDeletion() *errs.Error {
// 	return errs.FailedPrecondition("User account is scheduled for deletion.").
// 		Reason(ErrReasonUserScheduledDeletion)
// }
