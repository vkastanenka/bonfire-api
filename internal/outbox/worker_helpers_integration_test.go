//go:build integration

package outbox_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"bonfire-api/internal/outbox"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// fastCfg returns a worker config tuned for tests: tight polling, a 600ms lease
// (heartbeat every 200ms), and a fixed 20ms retry delay. Tests adjust public
// fields on the returned value.
func fastCfg() outbox.Config {
	c := outbox.Config{
		PollInterval:   50 * time.Millisecond,
		LeaseDuration:  600 * time.Millisecond,
		HandlerTimeout: 5 * time.Second,
		Concurrency:    4,
		SweepInterval:  100 * time.Millisecond,
	}
	c = outbox.ConfigWithMinLease(c, 100*time.Millisecond)
	return outbox.ConfigWithBackoff(c, func(int) time.Duration { return 20 * time.Millisecond })
}

// startWorker registers handlers, starts the worker, and stops it when the test
// ends. Call noLeaks and newRepo first so cleanup runs in the right order:
// worker stop, then pool close, then the leak check.
func startWorker(
	t *testing.T, repo *outbox.Repository, cfg outbox.Config,
	handlers map[string]outbox.Handler, setup ...func(*outbox.Worker),
) *outbox.Worker {
	t.Helper()

	w := outbox.NewWorker(repo, cfg)
	for typ, h := range handlers {
		w.RegisterHandler(typ, h)
	}
	for _, s := range setup {
		s(w)
	}

	ctx, cancel := context.WithCancel(context.Background())
	w.Start(ctx)

	t.Cleanup(func() {
		cancel()
		stopCtx, stop := context.WithTimeout(context.Background(), w.DrainTimeout()+5*time.Second)
		defer stop()
		w.Stop(stopCtx)
	})

	return w
}

// execLedger records every handler execution along with the EventInfo the worker
// supplied, so tests can check ids and attempt numbers across retries.
type execLedger struct {
	t    testing.TB
	mu   sync.Mutex
	runs map[uuid.UUID][]outbox.EventInfo
	ok   map[uuid.UUID]map[int32]bool // attempts whose handler returned success
}

func newExecLedger(t testing.TB) *execLedger {
	return &execLedger{
		t:    t,
		runs: map[uuid.UUID][]outbox.EventInfo{},
		ok:   map[uuid.UUID]map[int32]bool{},
	}
}

func (l *execLedger) record(ctx context.Context) outbox.EventInfo {
	info, ok := outbox.EventInfoFrom(ctx)
	if !ok {
		l.t.Error("handler context carries no EventInfo")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.runs[info.ID] = append(l.runs[info.ID], info)
	return info
}

func (l *execLedger) infos(id uuid.UUID) []outbox.EventInfo {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]outbox.EventInfo(nil), l.runs[id]...)
}

func (l *execLedger) attempts(id uuid.UUID) []int32 {
	var out []int32
	for _, i := range l.infos(id) {
		out = append(out, i.Attempt)
	}
	return out
}

func (l *execLedger) succeed() outbox.Handler {
	return func(ctx context.Context, _ []byte) error {
		l.record(ctx)
		return nil
	}
}

// markSucceeded notes that the handler returned nil for this attempt.
func (l *execLedger) markSucceeded(id uuid.UUID, attempt int32) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.ok[id] == nil {
		l.ok[id] = map[int32]bool{}
	}
	l.ok[id][attempt] = true
}

// successSnapshot returns, per event, how many attempts completed successfully.
func (l *execLedger) successSnapshot() map[uuid.UUID]int {
	l.mu.Lock()
	defer l.mu.Unlock()

	out := make(map[uuid.UUID]int, len(l.ok))
	for id, attempts := range l.ok {
		out[id] = len(attempts)
	}
	return out
}

// createEvents inserts n pending events of eventType through the real
// constructor and repository.
func createEvents(t testing.TB, repo *outbox.Repository, eventType string, n int, opts ...outbox.NewOptions) []uuid.UUID {
	t.Helper()

	events := make([]*outbox.Event, n)
	ids := make([]uuid.UUID, n)
	for i := range events {
		e, err := outbox.New(eventType, "trace-1", map[string]int{"i": i}, opts...)
		if err != nil {
			t.Fatalf("outbox.New: %v", err)
		}
		events[i], ids[i] = e, e.ID
	}
	if err := repo.CreateBatch(context.Background(), events); err != nil {
		t.Fatalf("CreateBatch: %v", err)
	}
	return ids
}

// waitTerminal blocks until every id is processed or dead-lettered.
func waitTerminal(t testing.TB, pool *pgxpool.Pool, ids []uuid.UUID, timeout time.Duration) {
	t.Helper()

	eventually(t, timeout, func() bool {
		var n int
		err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM outbox_events
WHERE id = ANY($1) AND (processed_at IS NOT NULL OR dead_lettered_at IS NOT NULL)`, ids).Scan(&n)
		if err != nil {
			t.Fatalf("waitTerminal: %v", err)
		}
		return n == len(ids)
	}, "events never reached a terminal state")
}
