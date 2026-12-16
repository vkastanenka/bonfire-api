//go:build integration

package outbox_test

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"bonfire-api/internal/outbox"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// newEvent builds a valid event through the real constructor.
func newEvent(t testing.TB) *outbox.Event {
	t.Helper()
	e, err := outbox.New(testType, "trace-1", map[string]string{"k": "v"})
	if err != nil {
		t.Fatalf("outbox.New: %v", err)
	}
	return e
}

func countRows(t testing.TB, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM outbox_events`).Scan(&n); err != nil {
		t.Fatalf("countRows: %v", err)
	}
	return n
}

// freshenTerminal makes a processed or dead-lettered row look like it just
// finished, so it sits inside any retention window.
func freshenTerminal(t testing.TB, pool *pgxpool.Pool, id uuid.UUID) {
	t.Helper()
	mustExec(t, pool, `
UPDATE outbox_events
SET processed_at     = CASE WHEN processed_at     IS NOT NULL THEN now() END,
    dead_lettered_at = CASE WHEN dead_lettered_at IS NOT NULL THEN now() END
WHERE id = $1`, id)
}

// eventually polls cond until it returns true or timeout elapses.
func eventually(t testing.TB, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition not met within %v: %s", timeout, msg)
}

type logBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLogs routes the default slog logger into a buffer for the duration of
// the test. It changes global state, so never combine it with t.Parallel.
func captureLogs(t testing.TB) *logBuf {
	t.Helper()
	b := &logBuf{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(b, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return b
}
