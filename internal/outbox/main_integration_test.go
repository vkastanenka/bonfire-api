//go:build integration

package outbox

import (
	"context"
	"fmt"
	"os"
	"testing"

	"bonfire-api/internal/pgtest"
)

var pg *pgtest.Server

func TestMain(m *testing.M) { os.Exit(run(m)) }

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
