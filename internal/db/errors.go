package db

import "bonfire-api/internal/errs2"

// Sentinels for database failures. Match with errors.Is; derive a
// per-occurrence error with With(errs.Config{Cause: err}).
//
// Messages on non-private codes are sent to clients verbatim, so they must stay
// generic. Messages on INTERNAL, UNKNOWN, and DATA_LOSS errors are replaced
// with the code's default at format time and only reach logs.
var (
	// Startup and infrastructure.
	ErrConnStringEmpty   = errs.New(errs.CodeInternal, "DB_CONN_STRING_EMPTY", "Database connection string is empty.")
	ErrConnStringInvalid = errs.New(errs.CodeInternal, "DB_CONN_STRING_INVALID", "Database connection string is invalid.")
	ErrPoolConfigInvalid = errs.New(errs.CodeInternal, "DB_POOL_CONFIG_INVALID", "Database pool configuration is invalid.")
	ErrAuthFailed        = errs.New(errs.CodeInternal, "DB_AUTH_FAILED", "Database authentication failed.")
	ErrPingFailed        = errs.New(errs.CodeUnavailable, "DB_PING_FAILED", "Database connection ping failed.")
	ErrTXStartFailed     = errs.New(errs.CodeInternal, "DB_TX_START_FAILED", "Failed to begin database transaction.")
	ErrTXCommitFailed    = errs.New(errs.CodeInternal, "DB_TX_COMMIT_FAILED", "Failed to commit database transaction.")

	// Data and constraint failures.
	ErrNotFound          = errs.New(errs.CodeNotFound, "DB_NOT_FOUND", "The requested resource could not be found.")
	ErrAlreadyExists     = errs.New(errs.CodeAlreadyExists, "DB_ALREADY_EXISTS", "A resource with these details already exists.")
	ErrRequiredField     = errs.New(errs.CodeInvalidArgument, "DB_REQUIRED_FIELD_MISSING", "A required field is missing.")
	ErrForeignKey        = errs.New(errs.CodeInvalidArgument, "DB_FOREIGN_KEY_VIOLATION", "Referenced resource does not exist or was deleted.")
	ErrConstraint        = errs.New(errs.CodeInvalidArgument, "DB_CONSTRAINT_VIOLATION", "The provided value violates a domain constraint.")
	ErrStringTooLong     = errs.New(errs.CodeInvalidArgument, "DB_STRING_TOO_LONG", "A provided field exceeds the maximum allowed length.")
	ErrNumericOutOfRange = errs.New(errs.CodeOutOfRange, "DB_NUMERIC_OUT_OF_RANGE", "A numeric value was out of allowed range.")
	ErrInvalidData       = errs.New(errs.CodeInvalidArgument, "DB_INVALID_DATA_FORMAT", "Invalid data format provided.")

	// Runtime conditions.
	ErrConcurrency = errs.New(errs.CodeAborted, "DB_CONCURRENCY_CONFLICT", "Concurrent modification conflict. Please retry.")
	ErrTimeout     = errs.New(errs.CodeDeadlineExceeded, "DB_TIMEOUT", "Database operation timed out.")
	ErrCanceled    = errs.New(errs.CodeCancelled, "DB_CANCELED", "Database operation was canceled.")
	ErrUnavailable = errs.New(errs.CodeUnavailable, "DB_UNAVAILABLE", "Database service is temporarily unavailable.")
	ErrInternal    = errs.New(errs.CodeInternal, "DB_INTERNAL_ERROR", "An internal database error occurred.")
)
