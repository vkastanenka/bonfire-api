package db

import "bonfire-api/internal/pkg/errs"

const (
	ErrReasonDBConfigInvalid     = "DB_CONFIG_INVALID"
	ErrReasonDBURLInvalid        = "DB_URL_INVALID"
	ErrReasonDBPoolCreateFailed  = "DB_POOL_CREATE_FAILED"
	ErrReasonDBPingFailed        = "DB_PING_FAILED"
	ErrReasonDBTXStartFailed     = "DB_TX_START_FAILED"
	ErrReasonDBTXCommitFailed    = "DB_TX_COMMIT_FAILED"
	ErrReasonDBNotFound          = "DB_NOT_FOUND"
	ErrReasonDBAlreadyExists     = "DB_ALREADY_EXISTS"
	ErrReasonDBRequiredField     = "DB_REQUIRED_FIELD_MISSING"
	ErrReasonDBForeignKey        = "DB_FOREIGN_KEY_VIOLATION"
	ErrReasonDBConstraint        = "DB_CONSTRAINT_VIOLATION"
	ErrReasonDBStringTooLong     = "DB_STRING_TOO_LONG"
	ErrReasonDBNumericOutOfRange = "DB_NUMERIC_OUT_OF_RANGE"
	ErrReasonDBInvalidData       = "DB_INVALID_DATA_FORMAT"
	ErrReasonDBConcurrency       = "DB_CONCURRENCY_CONFLICT"
	ErrReasonDBTimeout           = "DB_TIMEOUT"
	ErrReasonDBCanceled          = "DB_CANCELED"
	ErrReasonDBUnavailable       = "DB_UNAVAILABLE"
	ErrReasonDBInternal          = "DB_INTERNAL_ERROR"
)

// ErrConfigInvalid reports a missing database connection string.
func ErrConfigInvalid() *errs.Error {
	return errs.Internal("Database connection string is empty.").
		Reason(ErrReasonDBConfigInvalid)
}

// ErrURLInvalid reports an unparseable database connection string.
func ErrURLInvalid() *errs.Error {
	return errs.Internal("Database connection string is invalid.").
		Reason(ErrReasonDBURLInvalid)
}

// ErrPoolCreateFailed reports a failure to create the connection pool.
func ErrPoolCreateFailed() *errs.Error {
	return errs.Internal("Failed to create database pool.").
		Reason(ErrReasonDBPoolCreateFailed)
}

// ErrPingFailed returns an Unavailable error when the database connectivity check fails during setup.
func ErrPingFailed() *errs.Error {
	return errs.Unavailable("Database connection ping failed.").
		Reason(ErrReasonDBPingFailed)
}

// ErrTXStartFailed returns an Internal error when a database transaction cannot be started.
func ErrTXStartFailed() *errs.Error {
	return errs.Internal("Failed to begin database transaction.").
		Reason(ErrReasonDBTXStartFailed)
}

// ErrTXCommitFailed returns an Internal error when a database transaction cannot be committed.
func ErrTXCommitFailed() *errs.Error {
	return errs.Internal("Failed to commit database transaction.").
		Reason(ErrReasonDBTXCommitFailed)
}

// ErrNotFound returns a NotFound error when a requested database record does not exist.
func ErrNotFound() *errs.Error {
	return errs.NotFound("The requested resource could not be found.").
		Reason(ErrReasonDBNotFound)
}

// ErrAlreadyExists returns an AlreadyExists error when a database uniqueness constraint is violated.
func ErrAlreadyExists() *errs.Error {
	return errs.AlreadyExists("A resource with these details already exists.").
		Reason(ErrReasonDBAlreadyExists)
}

// ErrRequiredField returns an InvalidArgument error when a required database field is missing.
func ErrRequiredField() *errs.Error {
	return errs.InvalidArgument("A required field is missing.").
		Reason(ErrReasonDBRequiredField)
}

// ErrForeignKey returns an InvalidArgument error when a referenced database resource does not exist.
func ErrForeignKey() *errs.Error {
	return errs.InvalidArgument("Referenced resource does not exist or was deleted.").
		Reason(ErrReasonDBForeignKey)
}

// ErrConstraint returns an InvalidArgument error when a database check constraint is violated.
func ErrConstraint() *errs.Error {
	return errs.InvalidArgument("The provided value violates a domain constraint.").
		Reason(ErrReasonDBConstraint)
}

// ErrStringTooLong returns an InvalidArgument error when a string exceeds its database column limit.
func ErrStringTooLong() *errs.Error {
	return errs.InvalidArgument("A provided field exceeds the maximum allowed length.").
		Reason(ErrReasonDBStringTooLong)
}

// ErrNumericOutOfRange returns an OutOfRange error when a numeric value exceeds its database type range.
func ErrNumericOutOfRange() *errs.Error {
	return errs.OutOfRange("A numeric value was out of allowed range.").
		Reason(ErrReasonDBNumericOutOfRange)
}

// ErrInvalidData returns an InvalidArgument error when a database value has an invalid format.
func ErrInvalidData() *errs.Error {
	return errs.InvalidArgument("Invalid data format provided.").
		Reason(ErrReasonDBInvalidData)
}

// ErrConcurrency returns an Aborted error when a database operation encounters a concurrency conflict.
func ErrConcurrency() *errs.Error {
	return errs.Aborted("Concurrent modification conflict. Please retry.").
		Reason(ErrReasonDBConcurrency)
}

// ErrTimeout returns a DeadlineExceeded error when a database operation exceeds its allowed time.
func ErrTimeout() *errs.Error {
	return errs.DeadlineExceeded("Database operation timed out.").
		Reason(ErrReasonDBTimeout)
}

// ErrCanceled returns a Canceled error when a database operation is canceled by its context.
func ErrCanceled() *errs.Error {
	return errs.Cancelled("Database operation was canceled.").
		Reason(ErrReasonDBCanceled)
}

// ErrUnavailable returns an Unavailable error when the database service cannot be reached or is temporarily unavailable.
func ErrUnavailable() *errs.Error {
	return errs.Unavailable("Database service is temporarily unavailable.").
		Reason(ErrReasonDBUnavailable)
}

// ErrInternal returns an Internal error for unexpected database failures that cannot be classified more specifically.
func ErrInternal() *errs.Error {
	return errs.Internal("An internal database error occurred.").
		Reason(ErrReasonDBInternal)
}
