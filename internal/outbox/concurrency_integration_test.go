//go:build integration

package outbox_test

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"bonfire-api/internal/db"
	"bonfire-api/internal/outbox"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ---------------------------------------------------------------- helpers

// seedMany inserts n pending rows in one statement and returns their ids.
func seedMany(t testing.TB, pool *pgxpool.Pool, n int, eventType string) []uuid.UUID {
	t.Helper()

	rows, err := pool.Query(context.Background(), `
INSERT INTO outbox_events(id, type, payload, max_attempts)
SELECT gen_random_uuid(), $1, '{"k":1}'::jsonb, 3 FROM generate_series(1, $2::int)
RETURNING id`, eventType, n)
	if err != nil {
		t.Fatalf("seedMany: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		t.Fatalf("seedMany collect: %v", err)
	}
	return ids
}

// countWhere counts rows matching a constant SQL condition.
func countWhere(t testing.TB, pool *pgxpool.Pool, cond string) int {
	t.Helper()

	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM outbox_events WHERE `+cond).Scan(&n); err != nil {
		t.Fatalf("countWhere %q: %v", cond, err)
	}
	return n
}

// parallel starts n goroutines, releases them together, and waits for all.
func parallel(n int, fn func(i int)) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			fn(i)
		}()
	}
	close(start)
	wg.Wait()
}

// idLedger records which worker got each id and any id seen twice.
type idLedger struct {
	mu    sync.Mutex
	owner map[uuid.UUID]uuid.UUID
	dups  []uuid.UUID
}

func newLedger() *idLedger { return &idLedger{owner: map[uuid.UUID]uuid.UUID{}} }

func (l *idLedger) record(worker uuid.UUID, ids ...uuid.UUID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, id := range ids {
		if _, seen := l.owner[id]; seen {
			l.dups = append(l.dups, id)
			continue
		}
		l.owner[id] = worker
	}
}

// claimLoop claims random-sized batches until nothing is due. The lease is long
// enough that nothing expires mid-test.
func claimLoop(
	t *testing.T, repo *outbox.Repository, worker uuid.UUID, types []string,
	maxLimit int, led *idLedger, each func(*outbox.Event),
) {
	ctx := context.Background()
	for {
		limit := rand.IntN(maxLimit) + 1
		evs, err := repo.ClaimPending(ctx, worker, time.Minute, types, int32(limit))
		if err != nil {
			t.Errorf("ClaimPending: %v", err)
			return
		}
		if len(evs) > limit {
			t.Errorf("claimed %d events with limit %d", len(evs), limit)
		}
		if len(evs) == 0 {
			return
		}
		for _, e := range evs {
			led.record(worker, e.ID)
			if each != nil {
				each(e)
			}
		}
	}
}

// ---------------------------------------------------------------- claims

func TestConcurrency_ClaimIsExclusive(t *testing.T) {
	const (
		n        = 5000
		claimers = 16
	)
	repo, _, pool := newRepo(t)
	seedMany(t, pool, n, testType)

	led := newLedger()
	workers := make([]uuid.UUID, claimers)
	for i := range workers {
		workers[i] = uuid.New()
	}

	parallel(claimers, func(i int) {
		claimLoop(t, repo, workers[i], []string{testType}, 50, led, nil)
	})

	if len(led.dups) > 0 {
		t.Fatalf("%d events were claimed twice, e.g. %s", len(led.dups), led.dups[0])
	}
	if len(led.owner) != n {
		t.Fatalf("claimed %d distinct events, want %d", len(led.owner), n)
	}

	// The database must agree with what each claimer was told.
	rows, err := pool.Query(context.Background(), `SELECT id, locked_by, attempts FROM outbox_events`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id       uuid.UUID
			lockedBy *uuid.UUID
			attempts int32
		)
		if err := rows.Scan(&id, &lockedBy, &attempts); err != nil {
			t.Fatal(err)
		}
		if attempts != 1 {
			t.Errorf("event %s has attempts = %d, want 1", id, attempts)
		}
		if lockedBy == nil || *lockedBy != led.owner[id] {
			t.Errorf("event %s locked_by = %v, claimer recorded %s", id, lockedBy, led.owner[id])
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrency_ClaimRespectsTypeFilters(t *testing.T) {
	const (
		typeA = "a.event"
		typeB = "b.event"
		typeC = "c.event" // nobody handles it
	)
	repo, _, pool := newRepo(t)
	seedMany(t, pool, 1500, typeA)
	seedMany(t, pool, 1500, typeB)
	seedMany(t, pool, 500, typeC)

	sets := [][]string{{typeA}, {typeB}, {typeA, typeB}}
	led := newLedger()

	parallel(12, func(i int) {
		types := sets[i%len(sets)]
		worker := uuid.New()
		claimLoop(t, repo, worker, types, 40, led, func(e *outbox.Event) {
			ok := false
			for _, ty := range types {
				ok = ok || ty == e.Type
			}
			if !ok {
				t.Errorf("worker with types %v claimed an event of type %q", types, e.Type)
			}
		})
	})

	if len(led.dups) > 0 {
		t.Fatalf("%d events were claimed twice", len(led.dups))
	}
	if len(led.owner) != 3000 {
		t.Fatalf("claimed %d events, want 3000", len(led.owner))
	}
	if n := countWhere(t, pool, `type = 'c.event' AND (attempts <> 0 OR locked_by IS NOT NULL)`); n != 0 {
		t.Fatalf("%d events of the unhandled type were touched", n)
	}
}

// Claimers, the exhaustion sweep, and the janitor all hit the table at once.
// Every operation must succeed, nothing may be claimed or swept twice, and the
// final table must be exactly what the inputs imply.
func TestConcurrency_ClaimersRaceSweepAndJanitor(t *testing.T) {
	const (
		pending   = 2000
		exhausted = 200
		stale     = 200
		claimers  = 8
		sweepers  = 3
	)
	ctx := context.Background()
	repo, _, pool := newRepo(t)

	seedMany(t, pool, pending, testType)
	for range exhausted {
		seed(t, pool, stateFinalExpired) // only the sweep can finish these
	}
	for range stale {
		seed(t, pool, stateProcessed) // a minute old, so the janitor deletes them
	}

	claimed := newLedger()
	swept := newLedger()

	stop := make(chan struct{})
	var janitors sync.WaitGroup
	for range 3 {
		janitors.Add(1)
		go func() {
			defer janitors.Done()
			j := newJanitor(repo, 100)
			for {
				select {
				case <-stop:
					return
				default:
					j.Sweep(ctx)
					time.Sleep(5 * time.Millisecond)
				}
			}
		}()
	}

	parallel(claimers+sweepers, func(i int) {
		worker := uuid.New()
		if i < claimers {
			claimLoop(t, repo, worker, []string{testType}, 30, claimed, func(e *outbox.Event) {
				lease := outbox.Lease{EventID: e.ID, WorkerID: worker, Attempt: e.Attempts}
				if _, err := repo.MarkProcessed(ctx, lease); err != nil {
					t.Errorf("MarkProcessed %s: %v", e.ID, err)
				}
			})
			return
		}
		for {
			evs, err := repo.DeadLetterExhausted(ctx, 10)
			if err != nil {
				t.Errorf("DeadLetterExhausted: %v", err)
				return
			}
			if len(evs) == 0 {
				return
			}
			for _, e := range evs {
				swept.record(worker, e.ID)
			}
		}
	})

	close(stop)
	janitors.Wait()
	newJanitor(repo, 100).Sweep(ctx) // deterministic final pass

	if len(claimed.dups) > 0 || len(swept.dups) > 0 {
		t.Fatalf("duplicates: claimed %d, swept %d", len(claimed.dups), len(swept.dups))
	}
	if len(claimed.owner) != pending {
		t.Errorf("claimed %d, want %d", len(claimed.owner), pending)
	}
	if len(swept.owner) != exhausted {
		t.Errorf("swept %d, want %d", len(swept.owner), exhausted)
	}

	if n := countWhere(t, pool, `processed_at IS NOT NULL`); n != pending {
		t.Errorf("%d processed rows, want %d (stale ones should be deleted, fresh ones kept)", n, pending)
	}
	if n := countWhere(t, pool, `dead_lettered_at IS NOT NULL`); n != exhausted {
		t.Errorf("%d dead-lettered rows, want %d", n, exhausted)
	}
	if n := countWhere(t, pool, `processed_at IS NULL AND dead_lettered_at IS NULL`); n != 0 {
		t.Errorf("%d rows are neither processed nor dead-lettered", n)
	}
}

// ---------------------------------------------------------------- fencing races

// The original worker finishing a final attempt races the exhaustion sweep.
// Exactly one of them wins each row, and the loser must be told so.
func TestConcurrency_SweepVersusLateFinalize(t *testing.T) {
	const n = 200
	ctx := context.Background()
	repo, _, pool := newRepo(t)

	rows := make([]seeded, n)
	for i := range rows {
		rows[i] = seed(t, pool, stateFinalExpired)
	}

	markWon := make([]bool, n)
	swept := newLedger()

	parallel(n+3, func(i int) {
		if i < n {
			_, err := repo.MarkProcessed(ctx, rows[i].lease())
			switch {
			case err == nil:
				markWon[i] = true
			case !errors.Is(err, outbox.ErrLeaseLost):
				t.Errorf("MarkProcessed: unexpected error %v", err)
			}
			return
		}
		worker := uuid.New()
		for {
			evs, err := repo.DeadLetterExhausted(ctx, 10)
			if err != nil {
				t.Errorf("DeadLetterExhausted: %v", err)
				return
			}
			if len(evs) == 0 {
				return
			}
			for _, e := range evs {
				swept.record(worker, e.ID)
			}
		}
	})

	if len(swept.dups) > 0 {
		t.Fatalf("%d events swept twice", len(swept.dups))
	}

	var marks, sweeps int
	for i, s := range rows {
		r := getRow(t, pool, s.ID)
		processed, dead := r.ProcessedAt != nil, r.DeadLetteredAt != nil
		_, sweptIt := swept.owner[s.ID]

		if processed == dead {
			t.Errorf("row %s: processed=%v dead-lettered=%v, want exactly one", s.ID, processed, dead)
		}
		if markWon[i] != processed {
			t.Errorf("row %s: MarkProcessed reported win=%v but processed=%v", s.ID, markWon[i], processed)
		}
		if sweptIt != dead {
			t.Errorf("row %s: sweep reported swept=%v but dead-lettered=%v", s.ID, sweptIt, dead)
		}
		if r.LockedBy != nil || r.LeaseExpiresAt != nil {
			t.Errorf("row %s still holds a lease: %+v", s.ID, r)
		}
		if processed {
			marks++
		} else {
			sweeps++
		}
	}
	t.Logf("MarkProcessed won %d rows, the sweep won %d", marks, sweeps)
}

// A worker reclaims an expired event under the same worker id. The previous
// attempt's token must be dead for every operation, even raced against the new
// attempt finishing the event.
func TestConcurrency_ReclaimUnderSameWorkerFencesOldAttempt(t *testing.T) {
	const n = 100
	ctx := context.Background()
	repo, _, pool := newRepo(t)
	worker := uuid.New()

	old := make([]outbox.Lease, n)
	for i := range old {
		s := seed(t, pool, stateLeasedExpired)
		mustExec(t, pool, `UPDATE outbox_events SET locked_by = $2 WHERE id = $1`, s.ID, worker)
		s.Worker = worker
		old[i] = s.lease() // attempt 1
	}

	evs, err := repo.ClaimPending(ctx, worker, time.Minute, []string{testType}, n)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != n {
		t.Fatalf("reclaimed %d events, want %d", len(evs), n)
	}
	fresh := make(map[uuid.UUID]outbox.Lease, n)
	for _, e := range evs {
		if e.Attempts != 2 {
			t.Fatalf("reclaimed attempt = %d, want 2", e.Attempts)
		}
		fresh[e.ID] = outbox.Lease{EventID: e.ID, WorkerID: worker, Attempt: e.Attempts}
	}

	const ops = 5
	var (
		oldMark, oldFail, oldRenew, newMark = make([]error, n), make([]error, n), make([]error, n), make([]error, n)
		oldRelease                          = make([]int64, n)
		oldReleaseErr                       = make([]error, n)
	)
	parallel(n*ops, func(k int) {
		i := k / ops
		switch k % ops {
		case 0:
			_, oldMark[i] = repo.MarkProcessed(ctx, old[i])
		case 1:
			_, oldFail[i] = repo.Fail(ctx, old[i], outbox.Failure{Err: errors.New("stale"), RetryDelay: time.Second})
		case 2:
			oldRenew[i] = repo.RenewLease(ctx, old[i], time.Minute)
		case 3:
			oldRelease[i], oldReleaseErr[i] = repo.ReleaseLeaseBatch(ctx, worker, []outbox.Lease{old[i]})
		case 4:
			_, newMark[i] = repo.MarkProcessed(ctx, fresh[old[i].EventID])
		}
	})

	for i := range old {
		id := old[i].EventID
		for name, err := range map[string]error{"MarkProcessed": oldMark[i], "Fail": oldFail[i], "Renew": oldRenew[i]} {
			if !errors.Is(err, outbox.ErrLeaseLost) {
				t.Errorf("event %s: stale %s returned %v, want ErrLeaseLost", id, name, err)
			}
		}
		if oldReleaseErr[i] != nil || oldRelease[i] != 0 {
			t.Errorf("event %s: stale release returned (%d, %v), want (0, nil)", id, oldRelease[i], oldReleaseErr[i])
		}
		if newMark[i] != nil {
			t.Errorf("event %s: current attempt could not finish: %v", id, newMark[i])
		}

		r := getRow(t, pool, id)
		if r.ProcessedAt == nil || r.Attempts != 2 || r.DeadLetteredAt != nil || r.LastError != nil {
			t.Errorf("event %s ended in the wrong state: %+v", id, r)
		}
	}
}

// ---------------------------------------------------------------- locking

// Overlapping claimers and janitors must skip rows locked by someone else
// rather than wait for them.
func TestConcurrency_LockedRowsAreSkippedNotWaitedOn(t *testing.T) {
	ctx := context.Background()
	repo, _, pool := newRepo(t)

	p := seed(t, pool, statePending)
	pr := seed(t, pool, stateProcessed)
	d := seed(t, pool, stateDeadLettered)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx,
		`SELECT 1 FROM outbox_events WHERE id = ANY($1) FOR UPDATE`,
		[]uuid.UUID{p.ID, pr.ID, d.ID}); err != nil {
		t.Fatal(err)
	}

	type op struct {
		name string
		run  func(context.Context) (int, error)
	}
	worker := uuid.New()
	ops := []op{
		{"ClaimPending", func(c context.Context) (int, error) {
			evs, err := repo.ClaimPending(c, worker, time.Minute, []string{testType}, 10)
			return len(evs), err
		}},
		{"DeleteProcessedBatch", func(c context.Context) (int, error) {
			n, err := repo.DeleteProcessedBatch(c, 0, 10)
			return int(n), err
		}},
		{"DeleteDeadLetteredBatch", func(c context.Context) (int, error) {
			n, err := repo.DeleteDeadLetteredBatch(c, 0, 10)
			return int(n), err
		}},
	}

	check := func(phase string, want int) {
		for _, o := range ops {
			cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			start := time.Now()
			got, err := o.run(cctx)
			cancel()

			if err != nil {
				t.Fatalf("%s/%s: %v (blocked on a locked row?)", phase, o.name, err)
			}
			if got != want {
				t.Errorf("%s/%s affected %d rows, want %d", phase, o.name, got, want)
			}
			if time.Since(start) > 2*time.Second {
				t.Errorf("%s/%s took %v; it should skip locked rows immediately", phase, o.name, time.Since(start))
			}
		}
	}

	check("while locked", 0)

	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	check("after unlock", 1)
}

// The exhaustion sweep must skip rows another transaction has locked, so
// overlapping sweeps (and a worker finalizing a row) never block each other.
func TestConcurrency_SweepSkipsLockedRows(t *testing.T) {
	ctx := context.Background()
	repo, _, pool := newRepo(t)

	locked := seed(t, pool, stateFinalExpired)
	free := seed(t, pool, stateFinalExpired)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM outbox_events WHERE id = $1 FOR UPDATE`, locked.ID); err != nil {
		t.Fatal(err)
	}

	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	start := time.Now()
	evs, err := repo.DeadLetterExhausted(cctx, 10)
	if err != nil {
		t.Fatalf("sweep: %v (blocked on a locked row?)", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("sweep took %v; it should skip locked rows immediately", time.Since(start))
	}
	if len(evs) != 1 || evs[0].ID != free.ID {
		t.Fatalf("swept %d events, want exactly the unlocked one", len(evs))
	}
	if r := getRow(t, pool, locked.ID); r.DeadLetteredAt != nil {
		t.Errorf("the locked row was swept: %+v", r)
	}

	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	evs, err = repo.DeadLetterExhausted(ctx, 10)
	if err != nil || len(evs) != 1 || evs[0].ID != locked.ID {
		t.Fatalf("after unlock: swept %d events (err %v), want the previously locked one", len(evs), err)
	}
}

// Claims must take the longest-overdue event first. This pins the ordering
// itself, so it cannot depend on the query plan happening to produce it.
func TestClaim_TakesOldestDueFirst(t *testing.T) {
	ctx := context.Background()
	_, _, pool := newRepo(t)

	ids := make([]uuid.UUID, 5)
	for i := range ids {
		ids[i] = seed(t, pool, statePending).ID
	}
	// Seeded in a fixed order, due in the reverse order: ids[4] is the most overdue.
	for i, id := range ids {
		mustExec(t, pool, `UPDATE outbox_events SET next_attempt_at = now() - make_interval(mins => $2::int) WHERE id = $1`,
			id, i+1)
	}

	claimRepo := newSeqScanRepo(t, pool)

	worker := uuid.New()
	for want := 4; want >= 0; want-- {
		evs, err := claimRepo.ClaimPending(ctx, worker, time.Minute, []string{testType}, 1)
		if err != nil || len(evs) != 1 {
			t.Fatalf("claim: %d events, err %v", len(evs), err)
		}
		if evs[0].ID != ids[want] {
			t.Fatalf("claimed event %s, want the most overdue (index %d)", evs[0].ID, want)
		}
	}
}

// newSeqScanRepo returns a repository whose connections cannot use index scans,
// so the planner must sort explicitly. A claim query without ORDER BY then
// returns rows in heap order, which is exactly what FIFO tests need to catch.
func newSeqScanRepo(t testing.TB, pool *pgxpool.Pool) *outbox.Repository {
	t.Helper()

	cfg := pool.Config().Copy()
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	for _, p := range []string{"enable_indexscan", "enable_indexonlyscan", "enable_bitmapscan"} {
		cfg.ConnConfig.RuntimeParams[p] = "off"
	}

	p, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close) // runs before newRepo's cleanup, which drops the database

	return outbox.NewRepository(db.NewStore(p))
}
