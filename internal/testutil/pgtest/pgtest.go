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

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

const (
	// DefaultImage should match the Postgres major version used in production.
	// Override with TEST_POSTGRES_IMAGE.
	DefaultImage = "postgres:18-alpine"

	// DSNEnv attaches the tests to an already-running server (URL-form DSN)
	// instead of starting a container. Needed for go test -fuzz, whose worker
	// processes would otherwise each start their own container.
	DSNEnv = "TEST_POSTGRES_DSN"
)

// Server is a Postgres server plus a migrated template database.
type Server struct {
	container *tcpostgres.PostgresContainer // nil when attached to an external server
	baseDSN   string
	template  string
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

// Start launches Postgres (or attaches to $TEST_POSTGRES_DSN) and builds the
// migrated template database.
//
// fsync and friends are off for speed, so do not use this server for
// throughput benchmarks.
func Start(ctx context.Context, migrationsDir string) (*Server, error) {
	s := &Server{template: "bonfire_template"}

	if dsn := os.Getenv(DSNEnv); dsn != "" {
		s.baseDSN = dsn
		s.template = "tmpl_" + randHex() // each process builds its own
	} else {
		image := os.Getenv("TEST_POSTGRES_IMAGE")
		if image == "" {
			image = DefaultImage
		}

		ctr, err := tcpostgres.Run(ctx, image,
			tcpostgres.WithUsername("postgres"),
			tcpostgres.WithPassword("postgres"),
			testcontainers.WithCmd("postgres",
				"-c", "fsync=off",
				"-c", "synchronous_commit=off",
				"-c", "full_page_writes=off",
				"-c", "max_connections=300",
			),
			tcpostgres.BasicWaitStrategies(),
		)
		if err != nil {
			return nil, fmt.Errorf("pgtest: start container: %w", err)
		}
		s.container = ctr

		s.baseDSN, err = ctr.ConnectionString(ctx, "sslmode=disable")
		if err != nil {
			_ = ctr.Terminate(ctx)
			return nil, fmt.Errorf("pgtest: connection string: %w", err)
		}
	}

	adminCfg, err := pgxpool.ParseConfig(s.dsn("postgres"))
	if err == nil {
		adminCfg.MaxConns = 4
		s.admin, err = pgxpool.NewWithConfig(ctx, adminCfg)
	}
	if err != nil {
		s.Close(ctx)
		return nil, fmt.Errorf("pgtest: admin pool: %w", err)
	}

	if err := s.buildTemplate(ctx, migrationsDir); err != nil {
		s.Close(ctx)
		return nil, err
	}

	return s, nil
}

// Close drops the template (external server) or terminates the container.
func (s *Server) Close(ctx context.Context) {
	if s.container == nil && s.admin != nil {
		_, _ = s.admin.Exec(ctx, "DROP DATABASE IF EXISTS "+s.template+" WITH (FORCE)")
	}
	if s.admin != nil {
		s.admin.Close()
	}
	if s.container != nil {
		_ = s.container.Terminate(ctx)
	}
}

// NewDB returns a pool on a fresh private database cloned from the template.
// The database is dropped when t finishes.
func (s *Server) NewDB(t testing.TB) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()

	name := "t_" + randHex()

	s.createMu.Lock()
	_, err := s.admin.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s", name, s.template))
	s.createMu.Unlock()
	if err != nil {
		t.Fatalf("pgtest: create database: %v", err)
	}

	cfg, err := pgxpool.ParseConfig(s.dsn(name))
	if err != nil {
		t.Fatalf("pgtest: parse config: %v", err)
	}
	cfg.MaxConns = 20

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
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

func (s *Server) dsn(dbName string) string {
	u, err := url.Parse(s.baseDSN)
	if err != nil {
		panic(err) // the container produced it; cannot be malformed
	}
	u.Path = "/" + dbName
	return u.String()
}

func (s *Server) buildTemplate(ctx context.Context, migrationsDir string) error {
	if _, err := s.admin.Exec(ctx, "CREATE DATABASE "+s.template); err != nil {
		return fmt.Errorf("pgtest: create template: %w", err)
	}

	cfg, err := pgxpool.ParseConfig(s.dsn(s.template))
	if err != nil {
		return err
	}
	cfg.MaxConns = 2

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("pgtest: connect template: %w", err)
	}
	// The template must have zero sessions before it can be copied.
	defer pool.Close()

	files, err := filepath.Glob(filepath.Join(migrationsDir, "*.up.sql"))
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("pgtest: no *.up.sql files in %s", migrationsDir)
	}
	sort.Strings(files) // zero-padded versions sort lexically

	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	for _, f := range files {
		sql, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		// PgConn.Exec uses the simple protocol, which accepts multi-statement files.
		if _, err := conn.Conn().PgConn().Exec(ctx, string(sql)).ReadAll(); err != nil {
			return fmt.Errorf("pgtest: apply %s: %w", filepath.Base(f), err)
		}
	}

	return nil
}

func randHex() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
