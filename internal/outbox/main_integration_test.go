//go:build integration

package outbox_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"bonfire-api/internal/testutil/pgtest"

	"go.uber.org/goleak"
)

var (
	pg           *pgtest.Server
	leakBaseline goleak.Option
)

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	dir, err := pgtest.MigrationsDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	pg, err = pgtest.Start(ctx, dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer pg.Close(context.Background())

	// testcontainers leaves its own goroutines running, so a global
	// goleak.VerifyTestMain would always fail. Snapshot them instead and let
	// individual tests call noLeaks.
	leakBaseline = goleak.IgnoreCurrent()

	return m.Run()
}
