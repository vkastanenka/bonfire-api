//go:build integration

package outbox_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"bonfire-api/internal/outbox"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	chaosMaxAttempts = 5
	chaosStallFor    = 800 * time.Millisecond // longer than the 600ms lease, so heartbeats must carry it
	chaosIgnoreFor   = 2 * time.Second        // longer than HandlerTimeout (1s) plus the cancel grace
)

var errChaosRollback = errors.New("chaos: deliberate rollback")

// ---------------------------------------------------------------- workload

type chaosKind int

const (
	kindSucceed chaosKind = iota
	kindTransient
	kindFatal
	kindPanic
	kindStall
	kindIgnoreCtx
)

type chaosPayload struct{ P, N int }

// chaosDecide picks the outcome of one attempt from the seed and the event's
// producer and sequence number, never from its (random) id, so a seed replays
// the same workload.
func chaosDecide(seed uint64, p chaosPayload, attempt int32) chaosKind {
	var b [24]byte
	binary.LittleEndian.PutUint64(b[0:], uint64(p.P))
	binary.LittleEndian.PutUint64(b[8:], uint64(p.N))
	binary.LittleEndian.PutUint64(b[16:], uint64(attempt))
	h := fnv.New64a()
	_, _ = h.Write(b[:])

	u := rand.New(rand.NewPCG(seed, h.Sum64())).Float64()
	switch {
	case u < 0.70:
		return kindSucceed
	case u < 0.83:
		return kindTransient
	case u < 0.86:
		return kindFatal
	case u < 0.89:
		return kindPanic
	case u < 0.97:
		return kindStall
	default:
		return kindIgnoreCtx
	}
}

type chaosEnv struct {
	seed   uint64
	behave bool // false: every handler just succeeds
	led    *execLedger
}

func (c *chaosEnv) handle(ctx context.Context, raw []byte) error {
	info := c.led.record(ctx)
	err := c.run(ctx, info, raw) // a panic leaves this call before the mark below
	if err == nil {
		c.led.markSucceeded(info.ID, info.Attempt)
	}
	return err
}

func (c *chaosEnv) run(ctx context.Context, info outbox.EventInfo, raw []byte) error {
	if !c.behave {
		return nil
	}

	var p chaosPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return fmt.Errorf("%w: %v", outbox.ErrInvalidHandlerPayload, err)
	}

	switch chaosDecide(c.seed, p, info.Attempt) {
	case kindTransient:
		return errors.New("transient failure")
	case kindFatal:
		return fmt.Errorf("%w: fatal", outbox.ErrFatal)
	case kindPanic:
		panic("chaos panic")
	case kindStall:
		select {
		case <-time.After(chaosStallFor):
			return nil
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	case kindIgnoreCtx:
		time.Sleep(chaosIgnoreFor)
		return nil
	}
	return nil
}

// snapshot copies the ledger so it can be read while handlers may still run.
func (l *execLedger) snapshot() map[uuid.UUID][]outbox.EventInfo {
	l.mu.Lock()
	defer l.mu.Unlock()

	out := make(map[uuid.UUID][]outbox.EventInfo, len(l.runs))
	for id, rs := range l.runs {
		out[id] = append([]outbox.EventInfo(nil), rs...)
	}
	return out
}

// ---------------------------------------------------------------- harness

func chaosSeed(t *testing.T) uint64 {
	t.Helper()

	seed := uint64(time.Now().UnixNano())
	if s := os.Getenv("OUTBOX_CHAOS_SEED"); s != "" {
		v, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			t.Fatalf("bad OUTBOX_CHAOS_SEED %q: %v", s, err)
		}
		seed = v
	}

	t.Logf("chaos seed %d", seed)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("replay the workload with OUTBOX_CHAOS_SEED=%d", seed)
		}
	})
	return seed
}

func chaosDuration(t *testing.T) time.Duration {
	t.Helper()

	if s := os.Getenv("OUTBOX_CHAOS_DURATION"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			t.Fatalf("bad OUTBOX_CHAOS_DURATION %q", s)
		}
		return d
	}
	return 8 * time.Second
}

// chaosPause adds a fixed delay to every producer iteration, so long soaks can
// be run at a rate the workers sustain instead of building an unbounded backlog.
func chaosPause(t *testing.T) time.Duration {
	t.Helper()

	s := os.Getenv("OUTBOX_CHAOS_PAUSE")
	if s == "" {
		return 0
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		t.Fatalf("bad OUTBOX_CHAOS_PAUSE %q", s)
	}
	return d
}

// quietLogs keeps only error-level logs, which a long run would otherwise bury
// the test output under, and prints their tail if the test fails.
func quietLogs(t *testing.T) {
	t.Helper()

	b := &logBuf{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(b, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() {
		slog.SetDefault(prev)
		if t.Failed() {
			s := b.String()
			if len(s) > 8192 {
				s = "..." + s[len(s)-8192:]
			}
			t.Logf("error log tail:\n%s", s)
		}
	})
}

type chaosProfile struct {
	duration  time.Duration
	healthy   int
	zombies   int
	producers int
	behave    bool
}

type chaosRun struct {
	pool       *pgxpool.Pool
	led        *execLedger
	committed  []uuid.UUID
	rolledBack []uuid.UUID
}

func launchChaosWorker(t *testing.T, s *faultStore, cfg outbox.Config, h outbox.Handler) (stop func()) {
	t.Helper()

	w := outbox.NewWorkerWithStore(s, cfg)
	w.RegisterHandler(testType, h)

	ctx, cancel := context.WithCancel(context.Background())
	w.Start(ctx)

	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			stopCtx, done := context.WithTimeout(context.Background(), w.DrainTimeout()+5*time.Second)
			defer done()
			w.Stop(stopCtx)
		})
	}
	t.Cleanup(stop)
	return stop
}

func runChaos(t *testing.T, p chaosProfile) *chaosRun {
	t.Helper()
	quietLogs(t)
	noLeaks(t)

	seed := chaosSeed(t)
	repo, store, pool := newRepo(t)
	led := newExecLedger(t)
	env := &chaosEnv{seed: seed, behave: p.behave, led: led}

	cfg := fastCfg()
	cfg.HandlerTimeout = time.Second

	extraPause := chaosPause(t)

	var healthyStops, zombieStops []func()
	for range p.healthy {
		healthyStops = append(healthyStops, launchChaosWorker(t, &faultStore{Repository: repo}, cfg, env.handle))
	}
	for range p.zombies {
		// Claims and executes, but cannot renew or record results.
		z := &faultStore{
			Repository: repo,
			renewErr:   failAlways(errDB),
			markErr:    failAlways(errDB),
			failErr:    failAlways(errDB),
		}
		zombieStops = append(zombieStops, launchChaosWorker(t, z, cfg, env.handle))
	}

	var (
		mu         sync.Mutex
		committed  []uuid.UUID
		rolledBack []uuid.UUID
		stopProd   = make(chan struct{})
		prod       sync.WaitGroup
	)

	for i := range p.producers {
		prod.Add(1)
		go func() {
			defer prod.Done()

			rng := rand.New(rand.NewPCG(seed, uint64(i)+1))
			maxAttempts := int32(chaosMaxAttempts)
			seq := 0

			for {
				select {
				case <-stopProd:
					return
				default:
				}

				evs := make([]*outbox.Event, 1+rng.IntN(5))
				ids := make([]uuid.UUID, len(evs))
				for k := range evs {
					ev, err := outbox.New(testType, "", chaosPayload{P: i, N: seq},
						outbox.NewOptions{MaxAttempts: &maxAttempts})
					if err != nil {
						t.Errorf("outbox.New: %v", err)
						return
					}
					evs[k], ids[k] = ev, ev.ID
					seq++
				}

				rollback := rng.Float64() < 0.10
				err := store.ExecTx(context.Background(), func(ctx context.Context) error {
					var err error
					if len(evs) == 1 {
						err = repo.Create(ctx, evs[0])
					} else {
						err = repo.CreateBatch(ctx, evs)
					}
					if err != nil {
						return err
					}
					if rollback {
						return errChaosRollback
					}
					return nil
				})

				mu.Lock()
				switch {
				case rollback && err == nil:
					t.Error("a transaction meant to roll back committed")
				case rollback:
					rolledBack = append(rolledBack, ids...)
				case err != nil:
					t.Errorf("a transaction failed unexpectedly: %v", err)
				default:
					committed = append(committed, ids...)
				}
				mu.Unlock()

				select {
				case <-stopProd:
					return
				case <-time.After(time.Duration(20+rng.IntN(60))*time.Millisecond + extraPause):
				}
			}
		}()
	}

	time.Sleep(p.duration)
	close(stopProd)
	prod.Wait()

	for _, stop := range zombieStops {
		stop()
	}

	if len(committed) == 0 {
		t.Fatal("no events were produced")
	}

	waitQuiesce(t, pool, committed, max(2*time.Minute, p.duration/2))

	// Stop everything before reading the ledger so no execution is still in flight.
	for _, stop := range healthyStops {
		stop()
	}

	return &chaosRun{pool: pool, led: led, committed: committed, rolledBack: rolledBack}
}

func waitQuiesce(t *testing.T, pool *pgxpool.Pool, ids []uuid.UUID, timeout time.Duration) {
	t.Helper()

	deadline := time.Now().Add(timeout)
	for {
		var open, leased, exhausted int
		err := pool.QueryRow(context.Background(), `
SELECT count(*) FILTER (WHERE processed_at IS NULL AND dead_lettered_at IS NULL),
       count(*) FILTER (WHERE processed_at IS NULL AND dead_lettered_at IS NULL AND locked_by IS NOT NULL),
       count(*) FILTER (WHERE processed_at IS NULL AND dead_lettered_at IS NULL AND attempts >= max_attempts)
FROM outbox_events WHERE id = ANY($1)`, ids).Scan(&open, &leased, &exhausted)
		if err != nil {
			t.Fatalf("waitQuiesce: %v", err)
		}
		if open == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d committed events never reached a terminal state (%d leased, %d out of attempts)",
				open, len(ids), leased, exhausted)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// ---------------------------------------------------------------- verification

type chaosStats struct {
	events, processed, dead int
	executions, duplicates  int // duplicates: executions beyond an event's first, including ordinary retries
	retries                 int
	eventsWithSuccess       int       // events where at least one handler run returned success
	redundantSuccesses      int       // handler runs that returned success for an event that already had one
	latency                 []float64 // p50, p95, p99 in seconds
}

func verifyChaos(t *testing.T, r *chaosRun) chaosStats {
	t.Helper()
	ctx := context.Background()
	runs := r.led.snapshot()

	committed := make(map[uuid.UUID]bool, len(r.committed))
	for _, id := range r.committed {
		committed[id] = true
	}
	rolled := make(map[uuid.UUID]bool, len(r.rolledBack))
	for _, id := range r.rolledBack {
		rolled[id] = true
	}

	var st chaosStats
	successes := r.led.successSnapshot()

	// Ledger-only checks: nothing uncommitted ran, and no attempt ran twice.
	for id, rs := range runs {
		switch {
		case rolled[id]:
			t.Errorf("event %s executed although its transaction rolled back", id)
		case !committed[id]:
			t.Errorf("event %s executed but was never committed", id)
		}

		seen := map[int32]bool{}
		for _, info := range rs {
			if seen[info.Attempt] {
				t.Errorf("event %s: attempt %d executed twice", id, info.Attempt)
			}
			seen[info.Attempt] = true
		}

		st.executions += len(rs)
		if len(rs) > 1 {
			st.duplicates += len(rs) - 1
		}

		if n := successes[id]; n > 0 {
			st.eventsWithSuccess++
			st.redundantSuccesses += n - 1
		}
	}

	var rolledRows int
	if err := r.pool.QueryRow(ctx,
		`SELECT count(*) FROM outbox_events WHERE id = ANY($1)`, r.rolledBack).Scan(&rolledRows); err != nil {
		t.Fatal(err)
	}
	if rolledRows != 0 {
		t.Errorf("%d rows exist for rolled-back events", rolledRows)
	}

	rows, err := r.pool.Query(ctx, `
SELECT id, processed_at IS NOT NULL, dead_lettered_at IS NOT NULL,
       locked_by IS NOT NULL OR lease_expires_at IS NOT NULL,
       attempts, max_attempts, last_error
FROM outbox_events`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id                    uuid.UUID
			processed, dead, held bool
			attempts, maxAtt      int32
			lastErr               *string
		)
		if err := rows.Scan(&id, &processed, &dead, &held, &attempts, &maxAtt, &lastErr); err != nil {
			t.Fatal(err)
		}

		st.events++
		if !committed[id] {
			t.Errorf("phantom row %s was never committed", id)
			continue
		}

		if attempts > maxAtt {
			t.Errorf("event %s: attempts %d exceed max_attempts %d", id, attempts, maxAtt)
		}
		if held {
			t.Errorf("event %s still holds a lease", id)
		}
		st.retries += int(attempts) - 1

		rs := runs[id]
		switch {
		case processed && dead:
			t.Errorf("event %s is both processed and dead-lettered", id)
		case processed:
			st.processed++
			if successes[id] == 0 {
				t.Errorf("event %s is processed but no handler run ever returned success", id)
			}
			for _, info := range rs {
				if info.Attempt > attempts {
					t.Errorf("event %s: ran as attempt %d but the row says %d attempts", id, info.Attempt, attempts)
				}
			}
		case dead:
			st.dead++
			if attempts != maxAtt && !strings.Contains(derefStr(lastErr), "fatal") {
				t.Errorf("event %s was dead-lettered after %d/%d attempts without a fatal error (last_error %q)",
					id, attempts, maxAtt, derefStr(lastErr))
			}
		default:
			t.Errorf("event %s is neither processed nor dead-lettered", id)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	if st.events != len(r.committed) {
		t.Errorf("table has %d rows, want the %d committed events", st.events, len(r.committed))
	}

	_ = r.pool.QueryRow(ctx, `
SELECT percentile_cont(ARRAY[0.5, 0.95, 0.99])
       WITHIN GROUP (ORDER BY EXTRACT(EPOCH FROM processed_at - created_at))
FROM outbox_events WHERE processed_at IS NOT NULL`).Scan(&st.latency)

	return st
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func logChaosStats(t *testing.T, name string, st chaosStats) {
	t.Helper()

	redundant := 0.0
	if st.eventsWithSuccess > 0 {
		redundant = 100 * float64(st.redundantSuccesses) / float64(st.eventsWithSuccess)
	}
	t.Logf("chaos report (%s): events=%d processed=%d dead-lettered=%d executions=%d "+
		"extra-executions=%d (retries and redeliveries) retries=%d",
		name, st.events, st.processed, st.dead, st.executions, st.duplicates, st.retries)
	t.Logf("chaos report (%s): side effects completed more than once: %d redundant runs across %d events "+
		"(%.1f%% of events that succeeded at least once)",
		name, st.redundantSuccesses, st.eventsWithSuccess, redundant)
	if len(st.latency) == 3 {
		t.Logf("chaos report (%s): created->processed latency p50=%.0fms p95=%.0fms p99=%.0fms",
			name, st.latency[0]*1000, st.latency[1]*1000, st.latency[2]*1000)
	}
}

// ---------------------------------------------------------------- tests

// Workers crash-like and misbehave, producers roll back, handlers fail in every
// way. At the end every committed event is accounted for exactly once.
func TestChaos_Invariants(t *testing.T) {
	run := runChaos(t, chaosProfile{
		duration: chaosDuration(t), healthy: 2, zombies: 1, producers: 2, behave: true,
	})

	st := verifyChaos(t, run)
	logChaosStats(t, "faults", st)

	if st.processed+st.dead != st.events {
		t.Errorf("processed %d + dead-lettered %d != %d events", st.processed, st.dead, st.events)
	}
	if st.events < 50 {
		t.Errorf("only %d events; the run is too small to prove anything (raise OUTBOX_CHAOS_DURATION)", st.events)
	}
	if st.duplicates == 0 {
		t.Log("no duplicate executions occurred; the zombie worker may not have been exercised")
	}
}

// With nothing going wrong, delivery is exactly once: every event runs a single
// time, on its first attempt.
func TestChaos_NoFaultsMeansNoDuplicates(t *testing.T) {
	run := runChaos(t, chaosProfile{
		duration: min(chaosDuration(t), 5*time.Second), healthy: 3, producers: 2, behave: false,
	})

	st := verifyChaos(t, run)
	logChaosStats(t, "no faults", st)

	if st.dead != 0 || st.processed != st.events {
		t.Errorf("processed %d, dead-lettered %d of %d events; want all processed", st.processed, st.dead, st.events)
	}
	if st.duplicates != 0 {
		t.Errorf("%d duplicate executions without any fault", st.duplicates)
	}
	if st.redundantSuccesses != 0 {
		t.Errorf("%d side effects completed twice without any fault", st.redundantSuccesses)
	}
	for id, rs := range run.led.snapshot() {
		if len(rs) != 1 || rs[0].Attempt != 1 {
			t.Errorf("event %s ran %d times (first attempt %d), want exactly once as attempt 1", id, len(rs), rs[0].Attempt)
		}
	}

	var retried int
	if err := run.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM outbox_events WHERE attempts <> 1`).Scan(&retried); err != nil {
		t.Fatal(err)
	}
	if retried != 0 {
		t.Errorf("%d events needed more than one attempt without any fault", retried)
	}
}
