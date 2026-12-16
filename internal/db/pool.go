package db

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Configuration and startup errors returned during pool setup.
var (
	errEmptyConnString  = errors.New("db: connection string is empty")
	errNegativeLimit    = errors.New("db: connection limits must not be negative")
	errNegativeDuration = errors.New("db: pool durations must not be negative")
	errMinExceedsMax    = errors.New("db: min conns exceeds max conns")
	errParseConnString  = errors.New("db: parse connection string")
	errCreatePool       = errors.New("db: create pool")
	errPingPool         = errors.New("db: ping")
)

// defaultPingTimeout bounds the startup connectivity check when
// PoolConfig.PingTimeout is zero.
const defaultPingTimeout = 5 * time.Second

// PoolConfig configures the PostgreSQL connection pool.
// Zero-valued limits and durations keep the connection string's or pgx's
// defaults; a zero PingTimeout uses defaultPingTimeout.
type PoolConfig struct {
	ConnString        string
	MaxConns          int32
	MinConns          int32
	MaxConnLifetime   time.Duration
	MaxConnIdleTime   time.Duration
	HealthCheckPeriod time.Duration

	// PingTimeout bounds the connectivity check NewPool performs before
	// returning. The caller's context deadline still applies if it is shorter.
	PingTimeout time.Duration
}

// NewPool validates cfg, constructs a pgx connection pool, and verifies
// connectivity with a ping before returning. The caller is responsible for
// closing the returned pool.
func NewPool(ctx context.Context, cfg PoolConfig) (*pgxpool.Pool, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}

	config, err := pgxpool.ParseConfig(cfg.ConnString)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errParseConnString, err)
	}

	cfg.apply(config)

	// Check min/max after apply so values from the connection string and pgx
	// defaults are included alongside explicit PoolConfig overrides.
	if config.MinConns > config.MaxConns {
		return nil, fmt.Errorf("%w (min %d, max %d)",
			errMinExceedsMax, config.MinConns, config.MaxConns)
	}

	log := slog.With(
		slog.String("host", config.ConnConfig.Host),
		slog.Int("port", int(config.ConnConfig.Port)),
		slog.String("database", config.ConnConfig.Database),
	)
	log.InfoContext(ctx, "initializing db connection pool")
	start := time.Now()

	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errCreatePool, err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, cfg.pingTimeout())
	defer cancel()

	// Close the pool on ping failure so background connections and health
	// checkers do not leak when startup fails.
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("%w: %w", errPingPool, err)
	}

	log.InfoContext(ctx, "db connection pool established",
		slog.Duration("duration", time.Since(start)),
	)

	return pool, nil
}

// validate checks for a missing connection string and negative limits or
// durations before parsing or opening connections.
func (c PoolConfig) validate() error {
	if c.ConnString == "" {
		return errEmptyConnString
	}
	if c.MaxConns < 0 || c.MinConns < 0 {
		return errNegativeLimit
	}
	if c.MaxConnLifetime < 0 || c.MaxConnIdleTime < 0 ||
		c.HealthCheckPeriod < 0 || c.PingTimeout < 0 {
		return errNegativeDuration
	}
	return nil
}

// pingTimeout returns the configured ping timeout or the default when unset.
func (c PoolConfig) pingTimeout() time.Duration {
	if c.PingTimeout > 0 {
		return c.PingTimeout
	}
	return defaultPingTimeout
}

// apply copies non zero fields from c onto config so explicit settings
// override connection string and pgx defaults.
func (c PoolConfig) apply(config *pgxpool.Config) {
	if c.MaxConns > 0 {
		config.MaxConns = c.MaxConns
	}
	if c.MinConns > 0 {
		config.MinConns = c.MinConns
	}
	if c.MaxConnLifetime > 0 {
		config.MaxConnLifetime = c.MaxConnLifetime
	}
	if c.MaxConnIdleTime > 0 {
		config.MaxConnIdleTime = c.MaxConnIdleTime
	}
	if c.HealthCheckPeriod > 0 {
		config.HealthCheckPeriod = c.HealthCheckPeriod
	}
}
