//go:build integration

package outbox

import (
	"context"
	"fmt"
	"os"
	"testing"

	"bonfire-api/internal/pgtest"
)

// pg holds the shared Postgres test server for the lifetime of this binary.
var pg *pgtest.Server

// TestMain boots a single Postgres container and template database before running
// integration tests in this package.
func TestMain(m *testing.M) { os.Exit(run(m)) }

// run resolves migrations, starts the test server, and ensures shutdown even
// when tests panic or fail.
func run(m *testing.M) int {
	ctx := context.Background()

	dir, err := pgtest.MigrationsDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	srv, err := pgtest.Start(ctx, dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer srv.Close(ctx)

	pg = srv
	return m.Run()
}
