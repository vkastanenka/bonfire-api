//go:build integration

package db

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// privateDSN returns a connection string for a fresh private test database.
func privateDSN(t *testing.T) string {
	t.Helper()
	return newPool(t).Config().ConnString()
}

func withQueryParam(t *testing.T, dsn, key, value string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	q := u.Query()
	q.Set(key, value)
	u.RawQuery = q.Encode()
	return u.String()
}

// closeAtEnd asserts no connection is checked out, then closes the pool.
func closeAtEnd(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	t.Cleanup(func() {
		assert.Zero(t, pool.Stat().AcquiredConns(), "connections still acquired at test end")
		pool.Close()
	})
}

func TestNewPool_Success(t *testing.T) {
	dsn := privateDSN(t)

	pool, err := NewPool(context.Background(), PoolConfig{
		ConnString:        dsn,
		MaxConns:          7,
		MinConns:          1,
		MaxConnLifetime:   time.Hour,
		MaxConnIdleTime:   10 * time.Minute,
		HealthCheckPeriod: 30 * time.Second,
		PingTimeout:       10 * time.Second,
	})
	require.NoError(t, err)
	require.NotNil(t, pool)
	closeAtEnd(t, pool)

	cfg := pool.Config()
	assert.EqualValues(t, 7, cfg.MaxConns)
	assert.EqualValues(t, 1, cfg.MinConns)
	assert.Equal(t, time.Hour, cfg.MaxConnLifetime)
	assert.Equal(t, 10*time.Minute, cfg.MaxConnIdleTime)
	assert.Equal(t, 30*time.Second, cfg.HealthCheckPeriod)

	var one int
	require.NoError(t, pool.QueryRow(context.Background(), "SELECT 1").Scan(&one))
	assert.Equal(t, 1, one)
}

func TestNewPool_ConnStringSettingsSurviveZeroConfig(t *testing.T) {
	dsn := withQueryParam(t, privateDSN(t), "pool_max_conns", "9")

	pool, err := NewPool(context.Background(), PoolConfig{ConnString: dsn})
	require.NoError(t, err)
	closeAtEnd(t, pool)

	assert.EqualValues(t, 9, pool.Config().MaxConns)
}

// The server is reachable but rejects the credentials: the failure must surface
// as a ping error wrapping the server's SQLSTATE, not as a connect error.
func TestNewPool_AuthFailure(t *testing.T) {
	u, err := url.Parse(privateDSN(t))
	require.NoError(t, err)
	const wrong = "wrong-password-xyz"
	u.User = url.UserPassword(u.User.Username(), wrong)

	pool, err := NewPool(context.Background(), PoolConfig{ConnString: u.String()})

	assert.Nil(t, pool)
	require.ErrorIs(t, err, errPingPool)

	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, pgerrcode.InvalidPassword, pgErr.Code)
	assert.NotContains(t, err.Error(), wrong)
}

func TestNewPool_Logs_Success(t *testing.T) {
	buf := captureLogs(t)
	dsn := privateDSN(t)

	pool, err := NewPool(context.Background(), PoolConfig{ConnString: dsn})
	require.NoError(t, err)
	closeAtEnd(t, pool)

	out := buf.String()
	assert.Contains(t, out, "initializing db connection pool")
	assert.Contains(t, out, "db connection pool established")
	assert.Contains(t, out, "duration=")
	assert.Contains(t, out, "database=t_", "should log the private test database name")

	u, err := url.Parse(dsn)
	require.NoError(t, err)
	if pw, ok := u.User.Password(); ok && pw != "" {
		assert.NotContains(t, out, pw, "logs must not contain the password")
	}
}
