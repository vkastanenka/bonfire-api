//go:build integration

package outbox_test

import (
	"context"
	"errors"
	"maps"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	pgCheckViolation  = "23514"
	pgUniqueViolation = "23505"
)

// insertWith inserts a row built from valid defaults plus overrides. Overrides
// are raw SQL expressions; they are test constants, never user input.
func insertWith(pool *pgxpool.Pool, over map[string]string) error {
	cols := map[string]string{
		"id":           "gen_random_uuid()",
		"type":         "'t'",
		"payload":      `'{"k":1}'::jsonb`,
		"max_attempts": "3",
	}
	maps.Copy(cols, over)

	names := make([]string, 0, len(cols))
	for k := range cols {
		names = append(names, k)
	}
	sort.Strings(names)

	vals := make([]string, len(names))
	for i, n := range names {
		vals[i] = cols[n]
	}

	q := "INSERT INTO outbox_events(" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(vals, ", ") + ")"
	_, err := pool.Exec(context.Background(), q)
	return err
}

func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

func TestConstraints_Reject(t *testing.T) {
	_, _, pool := newRepo(t)

	const (
		future1 = "now() + interval '1 hour'"
		future2 = "now() + interval '2 hours'"
	)

	cases := []struct {
		name string
		over map[string]string
	}{
		{"attempts negative", map[string]string{"attempts": "-1"}},
		{"attempts above max_attempts", map[string]string{"attempts": "4"}},
		{"max_attempts zero", map[string]string{"max_attempts": "0"}},
		{"type blank", map[string]string{"type": "'   '"}},
		{"type too long", map[string]string{"type": "repeat('x', 101)"}},
		{"last_error blank", map[string]string{"last_error": "'  '"}},
		{"last_error too long", map[string]string{"last_error": "repeat('x', 4097)"}},
		{"trace_id blank", map[string]string{"trace_id": "' '"}},
		{"trace_id too long", map[string]string{"trace_id": "repeat('x', 129)"}},
		{"payload empty object", map[string]string{"payload": "'{}'::jsonb"}},
		{"payload empty array", map[string]string{"payload": "'[]'::jsonb"}},
		{"payload at size limit", map[string]string{"payload": "jsonb_build_object('k', repeat('x', 102391))"}},
		{"locked_by without lease", map[string]string{"locked_by": "gen_random_uuid()"}},
		{"lease without locked_by", map[string]string{"lease_expires_at": future1}},
		{"processed and dead-lettered", map[string]string{"processed_at": "now()", "dead_lettered_at": "now()"}},
		{"lease differs from next_attempt_at", map[string]string{
			"locked_by": "gen_random_uuid()", "lease_expires_at": future1, "next_attempt_at": future2,
		}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := insertWith(pool, c.over)
			if err == nil {
				t.Fatal("insert succeeded, want check violation")
			}
			if code := sqlState(err); code != pgCheckViolation {
				t.Fatalf("SQLSTATE = %q, want %s: %v", code, pgCheckViolation, err)
			}
		})
	}
}

// TestConstraints_AcceptBoundaries proves the limits are inclusive where intended,
// so the rejections above are about the limit and not about something else.
func TestConstraints_AcceptBoundaries(t *testing.T) {
	_, _, pool := newRepo(t)

	cases := []struct {
		name string
		over map[string]string
	}{
		{"defaults only", nil},
		{"type at limit", map[string]string{"type": "repeat('x', 100)"}},
		{"last_error at limit", map[string]string{"last_error": "repeat('x', 4096)"}},
		{"trace_id at limit", map[string]string{"trace_id": "repeat('x', 128)"}},
		{"payload just under limit", map[string]string{"payload": "jsonb_build_object('k', repeat('x', 102390))"}},
		{"attempts equal to max", map[string]string{"attempts": "3"}},
		{"consistent lease", map[string]string{
			"locked_by":        "gen_random_uuid()",
			"lease_expires_at": "timestamptz '2030-01-01'",
			"next_attempt_at":  "timestamptz '2030-01-01'",
		}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := insertWith(pool, c.over); err != nil {
				t.Fatalf("insert failed: %v", err)
			}
		})
	}
}

func TestConstraints_DuplicateID(t *testing.T) {
	_, _, pool := newRepo(t)

	over := map[string]string{"id": "'00000000-0000-7000-8000-000000000001'::uuid"}
	if err := insertWith(pool, over); err != nil {
		t.Fatalf("first insert: %v", err)
	}
	err := insertWith(pool, over)
	if code := sqlState(err); code != pgUniqueViolation {
		t.Fatalf("SQLSTATE = %q, want %s: %v", code, pgUniqueViolation, err)
	}
}
