package user

import "bonfire-api/internal/errs"

var (
	fieldViolationReasonAlreadyExists = "ALREADY_EXISTS"
	fieldViolationReasonReserved      = "RESERVED"
	fieldViolationReasonUnchanged     = "UNCHANGED"
)

// Domain
var (
	ErrEmailUnchanged = errs.InvalidArgument("USER_EMAIL_UNCHANGED", "This is already your email.").WithDetails(
		errs.NewBadRequest(errs.NewFieldViolation("email", "This is already your email.", fieldViolationReasonUnchanged)),
	)
	ErrUsernameUnchanged = errs.InvalidArgument("USER_USERNAME_UNCHANGED", "This is already your username.").WithDetails(
		errs.NewBadRequest(errs.NewFieldViolation("username", "This is already your username.", fieldViolationReasonUnchanged)),
	)
	ErrMarshal         = errs.Internal("USER_MARSHAL_FAILED", "Failed to marshal user json.")
	ErrUnmarshal       = errs.Internal("USER_UNMARSHAL_FAILED", "Failed to unmarshal user json.")
	ErrPublicMarshal   = errs.Internal("USER_PUBLIC_MARSHAL_FAILED", "Failed to marshal public user json.")
	ErrPublicUnmarshal = errs.Internal("USER_PUBLIC_UNMARSHAL_FAILED", "Failed to unmarshal public user json.")
)

// db users
var (
	ErrNotFound    = errs.NotFound("USER_NOT_FOUND", "User not found.")
	ErrAccountGone = errs.Unauthenticated("ACCOUNT_NOT_FOUND", "Please sign in again.")
	ErrEmailTaken  = errs.AlreadyExists("USER_EMAIL_TAKEN", "This email is already taken.").WithDetails(
		errs.NewBadRequest(errs.NewFieldViolation("email", "This email is already taken.", fieldViolationReasonAlreadyExists)),
	)
	ErrUsernameTaken = errs.AlreadyExists("USER_USERNAME_TAKEN", "This username is already taken.").WithDetails(
		errs.NewBadRequest(errs.NewFieldViolation("username", "This username is already taken.", fieldViolationReasonAlreadyExists)),
	)
	ErrUsernameReserved = errs.InvalidArgument("USER_USERNAME_RESERVED", "This username is reserved.").WithDetails(
		errs.NewBadRequest(errs.NewFieldViolation("username", "This username is reserved.", fieldViolationReasonReserved)),
	)
)

// db user_passwords
var (
	ErrPasswordNotFound = errs.NotFound("USER_PASSWORD_NOT_FOUND", "Password not found.")
	ErrPasswordExists   = errs.AlreadyExists("USER_PASSWORD_EXISTS", "A password is already set.")
)

// db user_password_reset_requests
var (
	ErrPasswordResetLinkInvalid = errs.InvalidArgument("USER_PASSWORD_RESET_LINK_INVALID", "This link is invalid or has expired.")
)

// db user_email_update_requests
var (
	ErrEmailLinkInvalid = errs.InvalidArgument("USER_EMAIL_LINK_INVALID", "This link is invalid or has expired.")
	ErrAuthStateChanged = errs.Aborted("USER_AUTH_STATE_CHANGED", "Your account changed while processing this request. Please try again.")
)
