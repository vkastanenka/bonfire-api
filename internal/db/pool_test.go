package db

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// baseDSN is never dialed in this file; it only needs to parse.
const baseDSN = "postgres://u:p@127.0.0.1:5432/d?sslmode=disable"

// poolSettings is the subset of pgxpool.Config that PoolConfig.apply owns.
type poolSettings struct {
	MaxConns          int32
	MinConns          int32
	MaxConnLifetime   time.Duration
	MaxConnIdleTime   time.Duration
	HealthCheckPeriod time.Duration
}

func settingsOf(c *pgxpool.Config) poolSettings {
	return poolSettings{
		MaxConns:          c.MaxConns,
		MinConns:          c.MinConns,
		MaxConnLifetime:   c.MaxConnLifetime,
		MaxConnIdleTime:   c.MaxConnIdleTime,
		HealthCheckPeriod: c.HealthCheckPeriod,
	}
}

func parseConfig(t *testing.T, dsn string) *pgxpool.Config {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	return cfg
}

// ---------------------------------------------------------------------------
// validate
// ---------------------------------------------------------------------------

func TestPoolConfig_Validate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     PoolConfig
		wantErr error
	}{
		{"zero limits and durations are valid", PoolConfig{ConnString: baseDSN}, nil},
		{"all positive is valid", PoolConfig{
			ConnString: baseDSN, MaxConns: 10, MinConns: 2,
			MaxConnLifetime: time.Hour, MaxConnIdleTime: time.Minute, HealthCheckPeriod: time.Second,
		}, nil},

		{"empty conn string", PoolConfig{}, errEmptyConnString},
		{"empty conn string wins over negatives", PoolConfig{MaxConns: -1, MaxConnLifetime: -1}, errEmptyConnString},

		{"negative max conns", PoolConfig{ConnString: baseDSN, MaxConns: -1}, errNegativeLimit},
		{"negative min conns", PoolConfig{ConnString: baseDSN, MinConns: -1}, errNegativeLimit},
		{"limits checked before durations", PoolConfig{ConnString: baseDSN, MaxConns: -1, MaxConnLifetime: -1}, errNegativeLimit},

		{"negative lifetime", PoolConfig{ConnString: baseDSN, MaxConnLifetime: -time.Second}, errNegativeDuration},
		{"negative idle time", PoolConfig{ConnString: baseDSN, MaxConnIdleTime: -time.Second}, errNegativeDuration},
		{"negative health check", PoolConfig{ConnString: baseDSN, HealthCheckPeriod: -time.Second}, errNegativeDuration},

		{"negative ping timeout", PoolConfig{ConnString: baseDSN, PingTimeout: -time.Second}, errNegativeDuration},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.validate()
			if tt.wantErr == nil {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, tt.wantErr)
		})
	}
}

// ---------------------------------------------------------------------------
// apply
// ---------------------------------------------------------------------------

func TestPoolConfig_Apply_ZeroKeepsPgxDefaults(t *testing.T) {
	want := settingsOf(parseConfig(t, baseDSN))

	got := parseConfig(t, baseDSN)
	PoolConfig{ConnString: baseDSN}.apply(got)

	assert.Equal(t, want, settingsOf(got))
}

func TestPoolConfig_Apply_ZeroKeepsConnStringValues(t *testing.T) {
	dsn := baseDSN +
		"&pool_max_conns=7&pool_min_conns=2" +
		"&pool_max_conn_lifetime=2h&pool_max_conn_idle_time=10m&pool_health_check_period=20s"

	cfg := parseConfig(t, dsn)
	PoolConfig{ConnString: dsn}.apply(cfg)

	assert.Equal(t, poolSettings{
		MaxConns:          7,
		MinConns:          2,
		MaxConnLifetime:   2 * time.Hour,
		MaxConnIdleTime:   10 * time.Minute,
		HealthCheckPeriod: 20 * time.Second,
	}, settingsOf(cfg), "the DSN's pool_* parameters must survive a zero PoolConfig")
}

func TestPoolConfig_Apply_OverridesConnStringValues(t *testing.T) {
	dsn := baseDSN + "&pool_max_conns=7&pool_min_conns=2&pool_max_conn_lifetime=2h"

	cfg := parseConfig(t, dsn)
	PoolConfig{
		MaxConns:          20,
		MinConns:          5,
		MaxConnLifetime:   time.Minute,
		MaxConnIdleTime:   2 * time.Minute,
		HealthCheckPeriod: 3 * time.Second,
	}.apply(cfg)

	assert.Equal(t, poolSettings{
		MaxConns:          20,
		MinConns:          5,
		MaxConnLifetime:   time.Minute,
		MaxConnIdleTime:   2 * time.Minute,
		HealthCheckPeriod: 3 * time.Second,
	}, settingsOf(cfg))
}

// Each field must be applied independently: setting one must not disturb the rest.
func TestPoolConfig_Apply_FieldsAreIndependent(t *testing.T) {
	defaults := settingsOf(parseConfig(t, baseDSN))

	tests := []struct {
		name   string
		cfg    PoolConfig
		mutate func(*poolSettings)
	}{
		{"max conns", PoolConfig{MaxConns: 42}, func(s *poolSettings) { s.MaxConns = 42 }},
		{"min conns", PoolConfig{MinConns: 3}, func(s *poolSettings) { s.MinConns = 3 }},
		{"lifetime", PoolConfig{MaxConnLifetime: 90 * time.Minute}, func(s *poolSettings) { s.MaxConnLifetime = 90 * time.Minute }},
		{"idle time", PoolConfig{MaxConnIdleTime: 5 * time.Minute}, func(s *poolSettings) { s.MaxConnIdleTime = 5 * time.Minute }},
		{"health check", PoolConfig{HealthCheckPeriod: 7 * time.Second}, func(s *poolSettings) { s.HealthCheckPeriod = 7 * time.Second }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := defaults
			tt.mutate(&want)

			cfg := parseConfig(t, baseDSN)
			tt.cfg.apply(cfg)

			assert.Equal(t, want, settingsOf(cfg))
		})
	}
}

// ---------------------------------------------------------------------------
// NewPool: failures that happen before any connection is attempted
// ---------------------------------------------------------------------------

func TestNewPool_ValidationErrors(t *testing.T) {
	tests := []struct {
		name    string
		cfg     PoolConfig
		wantErr error
	}{
		{"empty conn string", PoolConfig{}, errEmptyConnString},
		{"negative limit", PoolConfig{ConnString: baseDSN, MinConns: -1}, errNegativeLimit},
		{"negative duration", PoolConfig{ConnString: baseDSN, HealthCheckPeriod: -1}, errNegativeDuration},
		{"negative ping timeout", PoolConfig{ConnString: baseDSN, PingTimeout: -1}, errNegativeDuration},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool, err := NewPool(context.Background(), tt.cfg)
			assert.Nil(t, pool)
			assert.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestNewPool_ParseError(t *testing.T) {
	const secret = "s3cr3t-pw"

	pool, err := NewPool(context.Background(), PoolConfig{
		ConnString: "postgres://user:" + secret + "@host:notaport/db",
	})

	assert.Nil(t, pool)
	require.ErrorIs(t, err, errParseConnString)
	assert.NotContains(t, err.Error(), secret, "a parse failure must not leak the password")
}

func TestNewPool_MinExceedsMax(t *testing.T) {
	tests := []struct {
		name string
		cfg  PoolConfig
	}{
		{"both explicit", PoolConfig{ConnString: baseDSN, MinConns: 5, MaxConns: 2}},
		{"both from conn string", PoolConfig{ConnString: baseDSN + "&pool_min_conns=5&pool_max_conns=2"}},
		{"min explicit, max from conn string", PoolConfig{
			ConnString: baseDSN + "&pool_max_conns=2", MinConns: 5,
		}},
		{"max explicit, min from conn string", PoolConfig{
			ConnString: baseDSN + "&pool_min_conns=5", MaxConns: 2,
		}},
		// No max anywhere, so the comparison is against pgx's default max
		// (max(4, NumCPU)), which this is far above.
		{"min explicit, max from pgx default", PoolConfig{ConnString: baseDSN, MinConns: 100_000}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool, err := NewPool(context.Background(), tt.cfg)

			assert.Nil(t, pool)
			require.ErrorIs(t, err, errMinExceedsMax)
			assert.Contains(t, err.Error(), "min", "message should report the offending values")
		})
	}
}
