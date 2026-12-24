package db

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"bonfire-api/internal/errs"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// fakeNetError is a net.Error with a configurable Timeout().
type fakeNetError struct{ timeout bool }

func (e fakeNetError) Error() string   { return "fake net error" }
func (e fakeNetError) Timeout() bool   { return e.timeout }
func (e fakeNetError) Temporary() bool { return false }

func pgErr(code string) *pgconn.PgError {
	return &pgconn.PgError{Code: code, Message: "synthetic"}
}

func pgConstraintErr(code, constraint string) *pgconn.PgError {
	return &pgconn.PgError{Code: code, Message: "synthetic", ConstraintName: constraint}
}

// connectionRefusedError returns a real *pgconn.ConnectError by dialing a
// port that was just released.
func connectionRefusedError(t *testing.T) error {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err = pgconn.Connect(ctx, "postgres://u:p@"+addr+"/d?sslmode=disable")
	var connErr *pgconn.ConnectError
	require.ErrorAs(t, err, &connErr, "expected a *pgconn.ConnectError")
	return err
}

// requireMapped asserts that got carries want (matched by code and reason via
// errs.Is) and still wraps the original cause.
func requireMapped(t *testing.T, got, cause error, want *errs.Error) {
	t.Helper()
	require.NotNil(t, errs.As(got), "result must carry an *errs.Error")
	assert.ErrorIs(t, got, want)
	assert.ErrorIs(t, got, cause, "cause must be preserved")
}

// ---------------------------------------------------------------------------
// sentinel contract
// ---------------------------------------------------------------------------

// Pins the public code and reason of each sentinel; callers and API clients
// depend on these strings.
func TestSentinels_Contract(t *testing.T) {
	tests := []struct {
		sentinel *errs.Error
		code     errs.Code
		reason   string
	}{
		{ErrNotFound, errs.CodeNotFound, "DB_NOT_FOUND"},
		{ErrAlreadyExists, errs.CodeAlreadyExists, "DB_ALREADY_EXISTS"},
		{ErrConcurrency, errs.CodeAborted, "DB_CONCURRENCY_CONFLICT"},
		{ErrTimeout, errs.CodeDeadlineExceeded, "DB_TIMEOUT"},
		{ErrCanceled, errs.CodeCancelled, "DB_CANCELED"},
		{ErrUnavailable, errs.CodeUnavailable, "DB_UNAVAILABLE"},
		{ErrInternal, errs.CodeInternal, "DB_INTERNAL_ERROR"},
		{ErrNestedTx, errs.CodeInternal, "DB_NESTED_TX"},
	}

	for _, tt := range tests {
		t.Run(tt.reason, func(t *testing.T) {
			assert.Equal(t, tt.code, tt.sentinel.Code())
			assert.Equal(t, tt.reason, tt.sentinel.Reason())
		})
	}
}

// ---------------------------------------------------------------------------
// classification
// ---------------------------------------------------------------------------

func TestErrorMapper_Map_Classification(t *testing.T) {
	refused := connectionRefusedError(t)

	tests := []struct {
		name string
		err  error
		want *errs.Error
	}{
		// pgx / context
		{"pgx.ErrNoRows", pgx.ErrNoRows, ErrNotFound},
		{"wrapped pgx.ErrNoRows", fmt.Errorf("get user: %w", pgx.ErrNoRows), ErrNotFound},
		{"context.DeadlineExceeded", context.DeadlineExceeded, ErrTimeout},
		{"wrapped DeadlineExceeded", fmt.Errorf("query: %w", context.DeadlineExceeded), ErrTimeout},
		{"context.Canceled", context.Canceled, ErrCanceled},

		// postgres server errors with explicit mappings
		{"unique_violation", pgErr(pgerrcode.UniqueViolation), ErrAlreadyExists},
		{"serialization_failure", pgErr(pgerrcode.SerializationFailure), ErrConcurrency},
		{"deadlock_detected", pgErr(pgerrcode.DeadlockDetected), ErrConcurrency},
		{"query_canceled", pgErr(pgerrcode.QueryCanceled), ErrTimeout},
		{"too_many_connections", pgErr(pgerrcode.TooManyConnections), ErrUnavailable},
		{"admin_shutdown", pgErr(pgerrcode.AdminShutdown), ErrUnavailable},
		{"crash_shutdown", pgErr(pgerrcode.CrashShutdown), ErrUnavailable},
		{"cannot_connect_now", pgErr(pgerrcode.CannotConnectNow), ErrUnavailable},
		{"wrapped PgError", fmt.Errorf("insert: %w", pgErr(pgerrcode.UniqueViolation)), ErrAlreadyExists},

		// connection exception class (08xxx) falls through to the class check
		{"connection_failure", pgErr(pgerrcode.ConnectionFailure), ErrUnavailable},
		{"connection_exception", pgErr(pgerrcode.ConnectionException), ErrUnavailable},

		// integrity violations with no override: currently Internal
		{"foreign_key_violation", pgErr(pgerrcode.ForeignKeyViolation), ErrInternal},
		{"not_null_violation", pgErr(pgerrcode.NotNullViolation), ErrInternal},
		{"check_violation", pgErr(pgerrcode.CheckViolation), ErrInternal},

		// other server errors
		{"syntax_error", pgErr(pgerrcode.SyntaxError), ErrInternal},
		{"unknown sqlstate", pgErr("XX000"), ErrInternal},

		// transport errors
		{"ConnectError", refused, ErrUnavailable},
		{"net.Error timeout", fakeNetError{timeout: true}, ErrTimeout},
		{"net.Error non-timeout", fakeNetError{timeout: false}, ErrUnavailable},
		{"wrapped net.Error timeout", fmt.Errorf("read: %w", fakeNetError{timeout: true}), ErrTimeout},
		{"io.ErrUnexpectedEOF", io.ErrUnexpectedEOF, ErrUnavailable},

		// documents current behavior: plain EOF is not a connection error
		{"io.EOF", io.EOF, ErrInternal},
		{"unknown error", errors.New("boom"), ErrInternal},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requireMapped(t, ErrorMapper{}.Map(tt.err), tt.err, tt.want)
		})
	}
}

// ---------------------------------------------------------------------------
// precedence
// ---------------------------------------------------------------------------

func TestErrorMapper_Map_Precedence(t *testing.T) {
	refused := connectionRefusedError(t)

	tests := []struct {
		name string
		err  error
		want *errs.Error
	}{
		{"deadline beats connect failure", errors.Join(refused, context.DeadlineExceeded), ErrTimeout},
		{"canceled beats connect failure", errors.Join(refused, context.Canceled), ErrCanceled},
		{"canceled beats pg error", errors.Join(pgErr(pgerrcode.UniqueViolation), context.Canceled), ErrCanceled},
		{"deadline beats pg error", errors.Join(pgErr(pgerrcode.UniqueViolation), context.DeadlineExceeded), ErrTimeout},
		{"pg error beats transport check", errors.Join(fakeNetError{}, pgErr(pgerrcode.SerializationFailure)), ErrConcurrency},
		{"no rows beats everything", errors.Join(context.Canceled, pgx.ErrNoRows), ErrNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requireMapped(t, ErrorMapper{}.Map(tt.err), tt.err, tt.want)
		})
	}
}

// ---------------------------------------------------------------------------
// nil and pass-through
// ---------------------------------------------------------------------------

func TestErrorMapper_Map_Nil(t *testing.T) {
	assert.NoError(t, ErrorMapper{}.Map(nil))
}

func TestErrorMapper_Map_ExistingAppErrorReturnedUnchanged(t *testing.T) {
	own := errs.InvalidArgument("SVC_BAD_INPUT", "bad input")

	tests := []struct {
		name string
		err  error
	}{
		{"direct", own},
		{"wrapped", fmt.Errorf("service: %w", own)},
		{"joined", errors.Join(errors.New("other"), own)},
		{"sentinel", ErrNotFound},
		{"app error wrapping a context error", ErrTimeout.WithCause(context.DeadlineExceeded)},
	}

	m := ErrorMapper{
		NotFound:    errs.NotFound("USER_NOT_FOUND", ""),
		Constraints: map[string]*errs.Error{"c": ErrAlreadyExists},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Same value: not a copy and not re-wrapped.
			assert.True(t, m.Map(tt.err) == tt.err, "expected the exact same error value back")
		})
	}
}

// ---------------------------------------------------------------------------
// overrides
// ---------------------------------------------------------------------------

func TestErrorMapper_NotFoundOverride(t *testing.T) {
	custom := errs.NotFound("USER_NOT_FOUND", "No such user.")
	m := ErrorMapper{NotFound: custom}

	t.Run("replaces the default for ErrNoRows", func(t *testing.T) {
		got := m.Map(pgx.ErrNoRows)
		requireMapped(t, got, pgx.ErrNoRows, custom)
		assert.NotErrorIs(t, got, ErrNotFound)
	})

	t.Run("does not affect other errors", func(t *testing.T) {
		in := pgErr(pgerrcode.UniqueViolation)
		got := m.Map(in)
		requireMapped(t, got, in, ErrAlreadyExists)
		assert.NotErrorIs(t, got, custom)
	})
}

func TestErrorMapper_ConstraintOverrides(t *testing.T) {
	emailTaken := errs.AlreadyExists("USER_EMAIL_TAKEN", "That email is already registered.")
	parentMissing := errs.FailedPrecondition("PARENT_MISSING", "Parent does not exist.")
	qtyInvalid := errs.InvalidArgument("QTY_INVALID", "Quantity must be positive.")

	m := ErrorMapper{Constraints: map[string]*errs.Error{
		"uniq_probe_email_key":     emailTaken,
		"fk_child_parent_fkey":     parentMissing,
		"check_probe_qty_positive": qtyInvalid,
		"nil_entry":                nil,
	}}

	t.Run("override beats the default mapping", func(t *testing.T) {
		in := pgConstraintErr(pgerrcode.UniqueViolation, "uniq_probe_email_key")
		got := m.Map(in)
		requireMapped(t, got, in, emailTaken)
		assert.NotErrorIs(t, got, ErrAlreadyExists)
	})

	t.Run("applies across class 23 codes", func(t *testing.T) {
		fk := pgConstraintErr(pgerrcode.ForeignKeyViolation, "fk_child_parent_fkey")
		requireMapped(t, m.Map(fk), fk, parentMissing)

		chk := pgConstraintErr(pgerrcode.CheckViolation, "check_probe_qty_positive")
		requireMapped(t, m.Map(chk), chk, qtyInvalid)
	})

	t.Run("unmatched constraint uses default mapping", func(t *testing.T) {
		in := pgConstraintErr(pgerrcode.UniqueViolation, "some_other_key")
		requireMapped(t, m.Map(in), in, ErrAlreadyExists)
	})

	t.Run("nil map entry falls through to default", func(t *testing.T) {
		in := pgConstraintErr(pgerrcode.UniqueViolation, "nil_entry")
		requireMapped(t, m.Map(in), in, ErrAlreadyExists)
	})

	t.Run("ignored for non class 23 codes", func(t *testing.T) {
		in := pgConstraintErr(pgerrcode.SerializationFailure, "uniq_probe_email_key")
		requireMapped(t, m.Map(in), in, ErrConcurrency)
	})
}
