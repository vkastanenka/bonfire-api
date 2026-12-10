package db

import (
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const testDSN = "postgres://user:pass@localhost:5432/app?sslmode=disable"

func TestPoolConfigValidate(t *testing.T) {
	tests := []struct {
		name string
		cfg  PoolConfig
		want error
	}{
		{"zero values use defaults", PoolConfig{ConnString: testDSN}, nil},
		{"empty conn string", PoolConfig{}, errEmptyConnString},
		{"negative max conns", PoolConfig{ConnString: testDSN, MaxConns: -1}, errNegativeLimit},
		{"negative min conns", PoolConfig{ConnString: testDSN, MinConns: -1}, errNegativeLimit},
		{"negative max lifetime", PoolConfig{ConnString: testDSN, MaxConnLifetime: -time.Second}, errNegativeDuration},
		{"negative max idle time", PoolConfig{ConnString: testDSN, MaxConnIdleTime: -time.Second}, errNegativeDuration},
		{"negative health check period", PoolConfig{ConnString: testDSN, HealthCheckPeriod: -time.Second}, errNegativeDuration},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.cfg.validate(); !errors.Is(err, tt.want) {
				t.Fatalf("validate() = %v, want %v", err, tt.want)
			}
		})
	}
}

// settings holds the pool fields that PoolConfig can override.
type settings struct {
	maxConns, minConns              int32
	lifetime, idleTime, healthCheck time.Duration
}

func settingsOf(c *pgxpool.Config) settings {
	return settings{c.MaxConns, c.MinConns, c.MaxConnLifetime, c.MaxConnIdleTime, c.HealthCheckPeriod}
}

func TestPoolConfigApply(t *testing.T) {
	parse := func(t *testing.T) *pgxpool.Config {
		t.Helper()
		c, err := pgxpool.ParseConfig(testDSN + "&pool_max_conns=7")
		if err != nil {
			t.Fatalf("ParseConfig() error = %v", err)
		}
		return c
	}

	t.Run("zero values keep existing settings", func(t *testing.T) {
		config := parse(t)
		want := settingsOf(config)

		PoolConfig{}.apply(config)

		if got := settingsOf(config); got != want {
			t.Fatalf("settings = %+v, want %+v", got, want)
		}
	})

	t.Run("non-zero values override", func(t *testing.T) {
		config := parse(t)

		PoolConfig{
			MaxConns:          20,
			MinConns:          2,
			MaxConnLifetime:   2 * time.Hour,
			MaxConnIdleTime:   10 * time.Minute,
			HealthCheckPeriod: 15 * time.Second,
		}.apply(config)

		want := settings{20, 2, 2 * time.Hour, 10 * time.Minute, 15 * time.Second}
		if got := settingsOf(config); got != want {
			t.Fatalf("settings = %+v, want %+v", got, want)
		}
	})
}

// All of these fail before any connection is attempted.
func TestNewPoolConfigErrors(t *testing.T) {
	tests := []struct {
		name string
		cfg  PoolConfig
		want error
	}{
		{"fails validation", PoolConfig{}, errEmptyConnString},
		{"unparseable setting", PoolConfig{ConnString: testDSN + "&pool_max_conns=abc"}, errParseConnString},
		{"min exceeds max", PoolConfig{ConnString: testDSN, MinConns: 10, MaxConns: 5}, errMinExceedsMax},
		{"min exceeds max from conn string", PoolConfig{ConnString: testDSN + "&pool_max_conns=5", MinConns: 10}, errMinExceedsMax},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool, err := NewPool(context.Background(), tt.cfg)
			if !errors.Is(err, tt.want) {
				t.Fatalf("NewPool() error = %v, want %v", err, tt.want)
			}
			if pool != nil {
				t.Fatal("NewPool() returned a pool with an error")
			}
		})
	}
}

// A local listener that never replies stands in for an unresponsive server.
func TestNewPoolPingFailure(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen() error = %v", err)
	}
	t.Cleanup(func() { ln.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	pool, err := NewPool(ctx, PoolConfig{
		ConnString: "postgres://user:pass@" + ln.Addr().String() + "/app?sslmode=disable",
	})
	if !errors.Is(err, errPingPool) {
		t.Fatalf("NewPool() error = %v, want %v", err, errPingPool)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("NewPool() error = %v, want it to wrap context.DeadlineExceeded", err)
	}
	if pool != nil {
		t.Fatal("NewPool() returned a pool with an error")
	}
}

func TestNewPoolIntegration(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := NewPool(ctx, PoolConfig{ConnString: dsn, MaxConns: 3})
	if err != nil {
		t.Fatalf("NewPool() error = %v", err)
	}
	t.Cleanup(pool.Close)

	if got := pool.Config().MaxConns; got != 3 {
		t.Errorf("MaxConns = %d, want 3", got)
	}

	var one int
	if err := pool.QueryRow(ctx, "SELECT 1").Scan(&one); err != nil {
		t.Fatalf("query error = %v", err)
	}
}
