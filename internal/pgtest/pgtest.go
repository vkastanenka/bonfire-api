//go:build integration

// Package pgtest provides throwaway Postgres databases for integration tests.
// One container is started per test binary and migrated once into a template
// database. Each test then gets a private copy via CREATE DATABASE ... TEMPLATE,
// which is a file-level copy and far cheaper than re-running migrations.
package pgtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

const (
	// image must match the Postgres major version used in production.
	image = "postgres:18-alpine"

	templateDB = "template_migrated"

	adminConns = 4
	testConns  = 5
)

// ---------------------------------------------------------------------------
// Server Lifecycle & Per-Test Databases
// ---------------------------------------------------------------------------

// Server is a Postgres container plus a migrated template database.
type Server struct {
	container *tcpostgres.PostgresContainer
	baseDSN   string
	admin     *pgxpool.Pool

	// createMu serializes CREATE DATABASE: concurrent copies of one template can
	// fail with "source database is being accessed by other users".
	createMu sync.Mutex
}

// MigrationsDir walks up from the working directory to go.mod and returns
// <module root>/db/migrations.
func MigrationsDir() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}

	// Ascend until go.mod anchors the repository root.
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return filepath.Join(dir, "db", "migrations"), nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("pgtest: go.mod not found above working directory")
		}
		dir = parent
	}
}

// Start launches a Postgres container with default settings and builds the
// migrated template database. Call Close when done.
func Start(ctx context.Context, migrationsDir string) (*Server, error) {
	ctr, err := tcpostgres.Run(ctx, image, tcpostgres.BasicWaitStrategies())
	if err != nil {
		return nil, fmt.Errorf("pgtest: start container: %w", err)
	}

	s := &Server{container: ctr}
	if err := s.setup(ctx, migrationsDir); err != nil {
		s.Close(ctx)
		return nil, err
	}

	return s, nil
}

// setup connects the admin pool and materializes the migrated template database.
func (s *Server) setup(ctx context.Context, migrationsDir string) error {
	var err error

	s.baseDSN, err = s.container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return fmt.Errorf("pgtest: connection string: %w", err)
	}

	s.admin, err = s.pool(ctx, "postgres", adminConns)
	if err != nil {
		return fmt.Errorf("pgtest: admin pool: %w", err)
	}

	return s.buildTemplate(ctx, migrationsDir)
}

// Close shuts down the admin pool and terminates the container.
func (s *Server) Close(ctx context.Context) {
	if s.admin != nil {
		s.admin.Close()
	}
	_ = s.container.Terminate(ctx)
}

// NewDB returns a pool on a fresh private database cloned from the template.
// The database is dropped when t finishes.
func (s *Server) NewDB(t testing.TB) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()

	name := "t_" + randHex()

	s.createMu.Lock()
	_, err := s.admin.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s", name, templateDB))
	s.createMu.Unlock()
	if err != nil {
		t.Fatalf("pgtest: create database: %v", err)
	}

	pool, err := s.pool(ctx, name, testConns)
	if err != nil {
		t.Fatalf("pgtest: connect: %v", err)
	}

	t.Cleanup(func() {
		pool.Close()
		_, _ = s.admin.Exec(context.Background(),
			fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", name))
	})

	return pool
}

// ---------------------------------------------------------------------------
// Template Database & Migrations
// ---------------------------------------------------------------------------

// buildTemplate creates templateDB, applies all up migrations, and waits for
// connections to drain so it can be cloned safely.
func (s *Server) buildTemplate(ctx context.Context, migrationsDir string) error {
	if _, err := s.admin.Exec(ctx, "CREATE DATABASE "+templateDB); err != nil {
		return fmt.Errorf("pgtest: create template: %w", err)
	}

	if err := s.migrate(ctx, migrationsDir); err != nil {
		return err
	}

	return s.waitForNoSessions(ctx, templateDB)
}

// migrate applies every *.up.sql file, in name order, to the template.
func (s *Server) migrate(ctx context.Context, migrationsDir string) error {
	files, err := filepath.Glob(filepath.Join(migrationsDir, "*.up.sql"))
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("pgtest: no *.up.sql files in %s", migrationsDir)
	}
	sort.Strings(files)

	conn, err := pgx.Connect(ctx, s.dsn(templateDB))
	if err != nil {
		return fmt.Errorf("pgtest: connect template: %w", err)
	}
	defer conn.Close(ctx)

	for _, f := range files {
		sql, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		if _, err := conn.PgConn().Exec(ctx, string(sql)).ReadAll(); err != nil {
			return fmt.Errorf("pgtest: apply %s: %w", filepath.Base(f), err)
		}
	}

	return nil
}

// waitForNoSessions blocks until dbName has no open sessions. A database can
// only be used as a template when nobody is connected to it, and the server
// can take a moment to reap a backend after the client disconnects.
func (s *Server) waitForNoSessions(ctx context.Context, dbName string) error {
	deadline := time.Now().Add(10 * time.Second)

	for {
		var n int
		err := s.admin.QueryRow(ctx,
			`SELECT count(*) FROM pg_stat_activity WHERE datname = $1`, dbName).Scan(&n)
		if err != nil {
			return fmt.Errorf("pgtest: check sessions: %w", err)
		}
		if n == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("pgtest: %s still has %d sessions", dbName, n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ---------------------------------------------------------------------------
// Connection & Naming Helpers
// ---------------------------------------------------------------------------

// pool builds a connection pool for dbName capped at maxConns.
func (s *Server) pool(ctx context.Context, dbName string, maxConns int32) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(s.dsn(dbName))
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = maxConns

	return pgxpool.NewWithConfig(ctx, cfg)
}

// dsn rewrites the database path of baseDSN to target dbName.
func (s *Server) dsn(dbName string) string {
	u, err := url.Parse(s.baseDSN)
	if err != nil {
		panic(err)
	}
	u.Path = "/" + dbName
	return u.String()
}

// randHex returns 16 random hex characters for unique test database names.
func randHex() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
