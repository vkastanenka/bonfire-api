package db

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"bonfire-api/internal/errs"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// assertMapped checks that got is an *errs.Error matching want, with cause kept.
func assertMapped(t *testing.T, got error, want *errs.Error, cause error) {
	t.Helper()

	if errs.As(got) == nil {
		t.Fatalf("Map() = %v, want an *errs.Error", got)
	}
	if !errors.Is(got, want) {
		t.Errorf("Map() = %v, want %v", got, want)
	}
	if !errors.Is(got, cause) {
		t.Errorf("Map() = %v, want it to wrap %v", got, cause)
	}
}

func TestErrorMapperMap(t *testing.T) {
	pg := func(code string) error { return &pgconn.PgError{Code: code} }

	tests := []struct {
		name string
		err  error
		want *errs.Error
	}{
		{"no rows", pgx.ErrNoRows, ErrNotFound},
		{"wrapped no rows", fmt.Errorf("get user: %w", pgx.ErrNoRows), ErrNotFound},
		{"deadline exceeded", context.DeadlineExceeded, ErrTimeout},
		{"canceled", context.Canceled, ErrCanceled},
		{"wrapped canceled", fmt.Errorf("query: %w", context.Canceled), ErrCanceled},

		{"unique violation", pg(pgerrcode.UniqueViolation), ErrAlreadyExists},
		{"wrapped pg error", fmt.Errorf("create: %w", pg(pgerrcode.UniqueViolation)), ErrAlreadyExists},
		{"serialization failure", pg(pgerrcode.SerializationFailure), ErrConcurrency},
		{"deadlock", pg(pgerrcode.DeadlockDetected), ErrConcurrency},
		{"query canceled", pg(pgerrcode.QueryCanceled), ErrTimeout},
		{"too many connections", pg(pgerrcode.TooManyConnections), ErrUnavailable},
		{"admin shutdown", pg(pgerrcode.AdminShutdown), ErrUnavailable},
		{"crash shutdown", pg(pgerrcode.CrashShutdown), ErrUnavailable},
		{"cannot connect now", pg(pgerrcode.CannotConnectNow), ErrUnavailable},
		{"connection exception", pg(pgerrcode.ConnectionFailure), ErrUnavailable},
		{"foreign key violation", pg(pgerrcode.ForeignKeyViolation), ErrInternal},
		{"check violation", pg(pgerrcode.CheckViolation), ErrInternal},
		{"not null violation", pg(pgerrcode.NotNullViolation), ErrInternal},
		{"unlisted pg code", pg(pgerrcode.SyntaxError), ErrInternal},

		{"network timeout", &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}, ErrTimeout},
		{"network failure", &net.OpError{Op: "dial", Err: errors.New("connection refused")}, ErrUnavailable},
		{"unexpected EOF", fmt.Errorf("read: %w", io.ErrUnexpectedEOF), ErrUnavailable},

		{"unknown error", errors.New("boom"), ErrInternal},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertMapped(t, ErrorMapper{}.Map(tt.err), tt.want, tt.err)
		})
	}
}

func TestErrorMapperOverrides(t *testing.T) {
	errUserNotFound := errs.NotFound("TEST_USER_NOT_FOUND", "User not found.")
	errEmailTaken := errs.AlreadyExists("TEST_EMAIL_TAKEN", "Email taken.")
	errChannelGone := errs.FailedPrecondition("TEST_CHANNEL_GONE", "Channel gone.")

	mapper := ErrorMapper{
		NotFound: errUserNotFound,
		Constraints: map[string]*errs.Error{
			"users_email_key":          errEmailTaken,
			"messages_channel_id_fkey": errChannelGone,
			"nil_entry_key":            nil,
		},
	}

	pg := func(code, constraint string) error {
		return &pgconn.PgError{Code: code, ConstraintName: constraint}
	}

	tests := []struct {
		name string
		err  error
		want *errs.Error
	}{
		{"not found", pgx.ErrNoRows, errUserNotFound},
		{"unique constraint", pg(pgerrcode.UniqueViolation, "users_email_key"), errEmailTaken},
		{"foreign key constraint", pg(pgerrcode.ForeignKeyViolation, "messages_channel_id_fkey"), errChannelGone},
		{"unmapped constraint", pg(pgerrcode.UniqueViolation, "users_username_key"), ErrAlreadyExists},
		{"nil entry falls through", pg(pgerrcode.UniqueViolation, "nil_entry_key"), ErrAlreadyExists},
		{"ignored for other codes", pg(pgerrcode.SerializationFailure, "users_email_key"), ErrConcurrency},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertMapped(t, mapper.Map(tt.err), tt.want, tt.err)
		})
	}
}

func TestErrorMapperPassThrough(t *testing.T) {
	domain := errs.NotFound("TEST_DOMAIN", "Domain error.")

	tests := []struct {
		name string
		err  error
	}{
		{"nil", nil},
		{"errs error", domain},
		{"wrapped errs error", fmt.Errorf("service: %w", domain)},
		{"errs error with database cause", domain.WithCause(pgx.ErrNoRows)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := (ErrorMapper{}).Map(tt.err); got != tt.err {
				t.Fatalf("Map() = %v, want %v unchanged", got, tt.err)
			}
		})
	}
}

func TestErrorMapperDoesNotMutateSentinels(t *testing.T) {
	_ = ErrorMapper{}.Map(pgx.ErrNoRows)

	if cause := ErrNotFound.Unwrap(); cause != nil {
		t.Fatalf("ErrNotFound cause = %v, want nil", cause)
	}
}

// Connecting to a closed port yields a real *pgconn.ConnectError.
func TestErrorMapperConnectError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen() error = %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := pgconn.Connect(ctx, "postgres://user:pass@"+addr+"/app?sslmode=disable")
	if err == nil {
		conn.Close(ctx)
		t.Fatal("Connect() succeeded, want an error")
	}

	assertMapped(t, ErrorMapper{}.Map(err), ErrUnavailable, err)
}
