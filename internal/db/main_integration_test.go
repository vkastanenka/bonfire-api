//go:build integration

package db

import (
	"context"
	"fmt"
	"os"
	"testing"

	"bonfire-api/internal/testutil/pgtest"
)

// testServer is shared by every integration test in this package. It is set
// once in TestMain; tests get private databases from it via newPool.
var testServer *pgtest.Server

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

// run exists so deferred cleanup executes before os.Exit.
func run(m *testing.M) int {
	ctx := context.Background()

	dir, err := pgtest.MigrationsDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "db tests:", err)
		return 1
	}

	srv, err := pgtest.Start(ctx, dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "db tests:", err)
		return 1
	}
	defer srv.Close(ctx)

	testServer = srv
	return m.Run()
}
