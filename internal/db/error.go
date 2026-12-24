package db

import (
	"context"
	"errors"
	"io"
	"net"

	"bonfire-api/internal/errs"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Database errors translated by ErrorMapper.
var (
	ErrNotFound      = errs.NotFound("DB_NOT_FOUND", "The requested resource could not be found.")
	ErrAlreadyExists = errs.AlreadyExists("DB_ALREADY_EXISTS", "A resource with these details already exists.")
	ErrConcurrency   = errs.Aborted("DB_CONCURRENCY_CONFLICT", "Concurrent modification conflict. Please retry.")
	ErrTimeout       = errs.DeadlineExceeded("DB_TIMEOUT", "Database operation timed out.")
	ErrCanceled      = errs.Cancelled("DB_CANCELED", "Database operation was canceled.")
	ErrUnavailable   = errs.Unavailable("DB_UNAVAILABLE", "Database service is temporarily unavailable.")
	ErrInternal      = errs.Internal("DB_INTERNAL_ERROR", "An internal database error occurred.")
	ErrNestedTx      = errs.Internal("DB_NESTED_TX", "Nested database transactions are not supported.")
)

// ErrorMapper translates database and transport errors into *errs.Error values
// for a single repository. NotFound overrides the default missing-row error,
// and Constraints maps specific Postgres constraint names to custom errors.
type ErrorMapper struct {
	NotFound    *errs.Error
	Constraints map[string]*errs.Error
}

// Map normalizes err into an *errs.Error with err as the cause.
// Nil errors and errors already carrying an *errs.Error in their chain are
// returned unchanged.
func (m ErrorMapper) Map(err error) error {
	if err == nil || errs.As(err) != nil {
		return err
	}

	return m.classify(err).WithCause(err)
}

// classify selects the matching sentinel *errs.Error for a non-nil error without
// an existing *errs.Error in its chain. Context and timeout errors are checked
// ahead of general connection failures so callers see cancellation or timeout
// semantics before availability errors.
func (m ErrorMapper) classify(err error) *errs.Error {
	var pgErr *pgconn.PgError
	var netErr net.Error

	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if m.NotFound != nil {
			return m.NotFound
		}
		return ErrNotFound
	case errors.Is(err, context.DeadlineExceeded):
		return ErrTimeout
	case errors.Is(err, context.Canceled):
		return ErrCanceled
	case errors.As(err, &pgErr):
		return m.classifyPG(pgErr)
	case errors.As(err, &netErr) && netErr.Timeout():
		return ErrTimeout
	case isConnectionError(err):
		return ErrUnavailable
	default:
		return ErrInternal
	}
}

// classifyPG maps a PostgreSQL server error to an *errs.Error. Repository specific
// constraint overrides are checked first on integrity constraint violations,
// followed by specific SQLSTATE codes before broad connection exception checks.
func (m ErrorMapper) classifyPG(pgErr *pgconn.PgError) *errs.Error {
	if pgerrcode.IsIntegrityConstraintViolation(pgErr.Code) {
		if e := m.Constraints[pgErr.ConstraintName]; e != nil {
			return e
		}
	}

	switch pgErr.Code {
	case pgerrcode.UniqueViolation:
		return ErrAlreadyExists
	case pgerrcode.SerializationFailure, pgerrcode.DeadlockDetected:
		return ErrConcurrency
	case pgerrcode.QueryCanceled:
		return ErrTimeout
	case pgerrcode.TooManyConnections, pgerrcode.AdminShutdown,
		pgerrcode.CrashShutdown, pgerrcode.CannotConnectNow:
		return ErrUnavailable
	}

	if pgerrcode.IsConnectionException(pgErr.Code) {
		return ErrUnavailable
	}
	return ErrInternal
}

// isConnectionError reports whether err indicates a connection or transport
// failure that should map to ErrUnavailable.
func isConnectionError(err error) bool {
	var connErr *pgconn.ConnectError
	var netErr net.Error
	return errors.As(err, &connErr) ||
		errors.As(err, &netErr) ||
		errors.Is(err, io.ErrUnexpectedEOF)
}
