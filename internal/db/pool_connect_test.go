package db

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

const testPassword = "s3cr3t-pw"

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// verifyNoLeaks snapshots current goroutines and, at the end of the test,
// fails if new ones are still running. Call it FIRST in a test: cleanups run
// LIFO, so this runs after every listener and pool cleanup registered later.
func verifyNoLeaks(t *testing.T) {
	t.Helper()
	ignore := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, ignore) })
}

// closedAddr returns a loopback address that nothing is listening on.
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	return addr
}

// blackHoleAddr returns a loopback address that accepts TCP connections and
// never sends a byte, so a client waits forever for the server's reply.
func blackHoleAddr(t *testing.T) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	var (
		mu    sync.Mutex
		conns []net.Conn
		done  = make(chan struct{})
	)
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()

	t.Cleanup(func() {
		_ = ln.Close()
		<-done
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})

	return ln.Addr().String()
}

func dsnFor(addr string) string {
	return "postgres://u:" + testPassword + "@" + addr + "/d?sslmode=disable"
}

// captureLogs routes the default slog logger into a buffer for the test.
// It mutates global state, so tests that use it must not call t.Parallel.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()

	buf := &bytes.Buffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

// requireTimeout asserts err is a timeout and that the mapper agrees.
func requireTimeout(t *testing.T, err error) {
	t.Helper()

	var netErr net.Error
	isTimeout := errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &netErr) && netErr.Timeout())
	require.True(t, isTimeout, "expected a timeout error, got: %v", err)
	assert.ErrorIs(t, ErrorMapper{}.Map(err), ErrTimeout)
}

// ---------------------------------------------------------------------------
// ping timeout setting
// ---------------------------------------------------------------------------

func TestPoolConfig_PingTimeout(t *testing.T) {
	assert.Equal(t, defaultPingTimeout, PoolConfig{}.pingTimeout(), "zero uses the default")
	assert.Equal(t, 3*time.Second, PoolConfig{PingTimeout: 3 * time.Second}.pingTimeout())
}

// ---------------------------------------------------------------------------
// startup failures
// ---------------------------------------------------------------------------

func TestNewPool_RefusedPort(t *testing.T) {
	verifyNoLeaks(t)

	start := time.Now()
	pool, err := NewPool(context.Background(), PoolConfig{
		ConnString:  dsnFor(closedAddr(t)),
		PingTimeout: 5 * time.Second,
	})

	assert.Nil(t, pool)
	require.ErrorIs(t, err, errPingPool)

	var connErr *pgconn.ConnectError
	assert.ErrorAs(t, err, &connErr)
	assert.Less(t, time.Since(start), 5*time.Second, "a refused port must fail fast, not wait out the timeout")
	assert.ErrorIs(t, ErrorMapper{}.Map(err), ErrUnavailable)
	assert.NotContains(t, err.Error(), testPassword, "startup errors must not leak the password")
}

// MinConns == MaxConns is the boundary of the min>max check and must be allowed.
// The refused port proves we got past validation to the ping.
func TestNewPool_MinEqualsMaxIsAllowed(t *testing.T) {
	verifyNoLeaks(t)

	pool, err := NewPool(context.Background(), PoolConfig{
		ConnString:  dsnFor(closedAddr(t)),
		MinConns:    2,
		MaxConns:    2,
		PingTimeout: 5 * time.Second,
	})

	assert.Nil(t, pool)
	require.ErrorIs(t, err, errPingPool)
	assert.NotErrorIs(t, err, errMinExceedsMax)
}

func TestNewPool_BlackHole_HitsPingTimeout(t *testing.T) {
	verifyNoLeaks(t)

	const timeout = 300 * time.Millisecond

	start := time.Now()
	pool, err := NewPool(context.Background(), PoolConfig{
		ConnString:  dsnFor(blackHoleAddr(t)),
		PingTimeout: timeout,
	})
	elapsed := time.Since(start)

	assert.Nil(t, pool)
	require.ErrorIs(t, err, errPingPool)
	requireTimeout(t, err)
	assert.GreaterOrEqual(t, elapsed, timeout*8/10, "must actually wait for the timeout")
	assert.Less(t, elapsed, 3*time.Second, "must not wait for the 5s default")
}

// A caller deadline shorter than PingTimeout wins.
func TestNewPool_BlackHole_ParentDeadlineWins(t *testing.T) {
	verifyNoLeaks(t)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	pool, err := NewPool(ctx, PoolConfig{ConnString: dsnFor(blackHoleAddr(t))}) // default 5s ping timeout
	elapsed := time.Since(start)

	assert.Nil(t, pool)
	require.ErrorIs(t, err, errPingPool)
	requireTimeout(t, err)
	assert.Less(t, elapsed, 3*time.Second)
}

func TestNewPool_PreCanceledContext(t *testing.T) {
	verifyNoLeaks(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	start := time.Now()
	pool, err := NewPool(ctx, PoolConfig{ConnString: dsnFor(blackHoleAddr(t))})

	assert.Nil(t, pool)
	require.ErrorIs(t, err, errPingPool)
	require.ErrorIs(t, err, context.Canceled)
	assert.ErrorIs(t, ErrorMapper{}.Map(err), ErrCanceled)
	assert.Less(t, time.Since(start), time.Second, "a canceled context must not wait for anything")
}

// ---------------------------------------------------------------------------
// logging
// ---------------------------------------------------------------------------

func TestNewPool_Logs_FailureOmitsPasswordAndSuccessMessage(t *testing.T) {
	verifyNoLeaks(t)
	buf := captureLogs(t)

	addr := closedAddr(t)
	host, port, err := net.SplitHostPort(addr)
	require.NoError(t, err)

	_, err = NewPool(context.Background(), PoolConfig{ConnString: dsnFor(addr)})
	require.Error(t, err)

	out := buf.String()
	assert.Contains(t, out, "initializing db connection pool")
	assert.Contains(t, out, "host="+host)
	assert.Contains(t, out, "port="+port)
	assert.Contains(t, out, "database=d")
	assert.NotContains(t, out, "db connection pool established", "must not claim success on failure")
	assert.NotContains(t, out, testPassword, "logs must not contain the password")
}
