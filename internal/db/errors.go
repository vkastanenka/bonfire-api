package db

import "bonfire-api/internal/errs"

// Sentinels for database failures. Match with errors.Is; derive a
// per-occurrence error with With(errs.Config{Cause: err}).
//
// Messages on non-private codes are sent to clients verbatim, so they must stay
// generic. Messages on INTERNAL, UNKNOWN, and DATA_LOSS errors are replaced
// with the code's default at format time and only reach logs.
var (
	// Startup and infrastructure.
	ErrConnStringEmpty   = errs.Internal("DB_CONN_STRING_EMPTY", "Database connection string is empty.")
	ErrConnStringInvalid = errs.Internal("DB_CONN_STRING_INVALID", "Database connection string is invalid.")
	ErrPoolConfigInvalid = errs.Internal("DB_POOL_CONFIG_INVALID", "Database pool configuration is invalid.")
	ErrAuthFailed        = errs.Internal("DB_AUTH_FAILED", "Database authentication failed.")
	ErrPingFailed        = errs.Unavailable("DB_PING_FAILED", "Database connection ping failed.")
	ErrTXStartFailed     = errs.Internal("DB_TX_START_FAILED", "Failed to begin database transaction.")
	ErrTXCommitFailed    = errs.Internal("DB_TX_COMMIT_FAILED", "Failed to commit database transaction.")

	// Data and constraint failures.
	ErrNotFound          = errs.NotFound("DB_NOT_FOUND", "The requested resource could not be found.")
	ErrAlreadyExists     = errs.AlreadyExists("DB_ALREADY_EXISTS", "A resource with these details already exists.")
	ErrRequiredField     = errs.InvalidArgument("DB_REQUIRED_FIELD_MISSING", "A required field is missing.")
	ErrForeignKey        = errs.InvalidArgument("DB_FOREIGN_KEY_VIOLATION", "Referenced resource does not exist or was deleted.")
	ErrConstraint        = errs.InvalidArgument("DB_CONSTRAINT_VIOLATION", "The provided value violates a domain constraint.")
	ErrStringTooLong     = errs.InvalidArgument("DB_STRING_TOO_LONG", "A provided field exceeds the maximum allowed length.")
	ErrNumericOutOfRange = errs.OutOfRange("DB_NUMERIC_OUT_OF_RANGE", "A numeric value was out of allowed range.")
	ErrInvalidData       = errs.InvalidArgument("DB_INVALID_DATA_FORMAT", "Invalid data format provided.")

	// Runtime conditions.
	ErrConcurrency = errs.Aborted("DB_CONCURRENCY_CONFLICT", "Concurrent modification conflict. Please retry.")
	ErrTimeout     = errs.DeadlineExceeded("DB_TIMEOUT", "Database operation timed out.")
	ErrCanceled    = errs.Cancelled("DB_CANCELED", "Database operation was canceled.")
	ErrUnavailable = errs.Unavailable("DB_UNAVAILABLE", "Database service is temporarily unavailable.")
	ErrInternal    = errs.Internal("DB_INTERNAL_ERROR", "An internal database error occurred.")
)
