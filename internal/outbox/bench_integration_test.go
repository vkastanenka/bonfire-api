//go:build integration

package outbox_test

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"bonfire-api/internal/outbox"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// These benchmarks must run against a server with default durability. Use
// scripts/bench.sh: the tests' default container disables fsync, which would hide
// the commit cost that dominates a real outbox.

var benchEnvOnce sync.Once

// requireDurable refuses to benchmark a server that skips fsync, and logs the
// environment once so every result is traceable.
func requireDurable(b *testing.B, pool *pgxpool.Pool) {
	b.Helper()

	show := func(name string) string {
		var v string
		if err := pool.QueryRow(context.Background(), "SHOW "+name).Scan(&v); err != nil {
			b.Fatalf("SHOW %s: %v", name, err)
		}
		return v
	}

	if show("fsync") != "on" || show("synchronous_commit") != "on" {
		b.Fatal("refusing to benchmark against a server with fsync or synchronous_commit off; " +
			"start one with scripts/bench.sh and set TEST_POSTGRES_DSN")
	}

	benchEnvOnce.Do(func() {
		b.Logf("postgres %s, shared_buffers=%s, max_connections=%s; go %s, GOMAXPROCS=%d",
			show("server_version"), show("shared_buffers"), show("max_connections"),
			runtime.Version(), runtime.GOMAXPROCS(0))
	})
}

// reportPerEvent converts the per-operation result into per-event metrics.
func reportPerEvent(b *testing.B, eventsPerOp int) {
	b.Helper()

	events := float64(b.N) * float64(eventsPerOp)
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/events, "ns/event")
	b.ReportMetric(events/b.Elapsed().Seconds(), "events/s")
}

// benchPayload is shaped like a real event (an email to send), about 120 bytes.
type benchPayload struct {
	UserID string `json:"userId"`
	Email  string `json:"email"`
	Kind   string `json:"kind"`
}

func benchEvents(b *testing.B, n int) []*outbox.Event {
	b.Helper()

	evs := make([]*outbox.Event, n)
	for i := range evs {
		e, err := outbox.New(testType, "trace-bench",
			benchPayload{UserID: uuid.NewString(), Email: "user@example.com", Kind: "verify_email"})
		if err != nil {
			b.Fatalf("outbox.New: %v", err)
		}
		evs[i] = e
	}
	return evs
}

// BenchmarkCreate measures the producer side: committing n events inside a
// transaction, the way a service writes them next to its business change. One
// op is one committed transaction. "single" issues one INSERT per event and
// "batch" a single COPY.
func BenchmarkCreate(b *testing.B) {
	for _, size := range []int{1, 10, 100, 1000} {
		for _, mode := range []string{"single", "batch"} {
			b.Run(fmt.Sprintf("events=%d/%s", size, mode), func(b *testing.B) {
				repo, store, pool := newRepo(b)
				requireDurable(b, pool)

				batches := make([][]*outbox.Event, b.N)
				for i := range batches {
					batches[i] = benchEvents(b, size)
				}

				ctx := context.Background()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					err := store.ExecTx(ctx, func(ctx context.Context) error {
						if mode == "batch" {
							return repo.CreateBatch(ctx, batches[i])
						}
						for _, e := range batches[i] {
							if err := repo.Create(ctx, e); err != nil {
								return err
							}
						}
						return nil
					})
					if err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				reportPerEvent(b, size)
			})
		}
	}
}

// BenchmarkLifecycle measures the consumer side's database cost per event with no
// handler work: one claim of `batch` events, then one MarkProcessed per event.
// Its inverse is the ceiling a single worker connection can reach, so real
// throughput is the lower of this and concurrency divided by handler time.
func BenchmarkLifecycle(b *testing.B) {
	for _, batch := range []int{1, 4, 16, 64} {
		b.Run(fmt.Sprintf("batch=%d", batch), func(b *testing.B) {
			repo, _, pool := newRepo(b)
			requireDurable(b, pool)

			_ = seedMany(b, pool, b.N*batch, testType)
			analyze(b, pool)

			ctx := context.Background()
			worker := uuid.New()
			types := []string{testType}

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				evs, err := repo.ClaimPending(ctx, worker, time.Minute, types, int32(batch))
				if err != nil || len(evs) != batch {
					b.Fatalf("claimed %d of %d events (err %v)", len(evs), batch, err)
				}
				for _, e := range evs {
					l := outbox.Lease{EventID: e.ID, WorkerID: worker, Attempt: e.Attempts}
					if _, err := repo.MarkProcessed(ctx, l); err != nil {
						b.Fatal(err)
					}
				}
			}
			b.StopTimer()
			reportPerEvent(b, batch)
		})
	}
}

// BenchmarkClaim measures claim latency against the size of the due backlog.
// After each claim the events are released again (untimed) so the backlog stays
// the size under test. The result therefore includes steady-state churn: the
// dead index entries and tuple versions that claims and releases leave behind.
func BenchmarkClaim(b *testing.B) {
	for _, backlog := range []int{1_000, 100_000, 1_000_000} {
		b.Run(fmt.Sprintf("backlog=%d", backlog), func(b *testing.B) {
			// The parent of sub-benchmarks runs once, so the table is built once.
			repo, _, pool := newRepo(b)
			requireDurable(b, pool)

			seedBulk(b, pool, bulk{count: backlog, typ: testType,
				next: ago("1 hour"), lease: "NULL", processed: "NULL", dead: "NULL"})
			analyze(b, pool)

			for _, limit := range []int{4, 64} {
				b.Run(fmt.Sprintf("limit=%d", limit), func(b *testing.B) {
					ctx := context.Background()
					worker := uuid.New()
					types := []string{testType}
					leases := make([]outbox.Lease, 0, limit)

					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						evs, err := repo.ClaimPending(ctx, worker, time.Minute, types, int32(limit))
						if err != nil || len(evs) != limit {
							b.Fatalf("claimed %d of %d events (err %v)", len(evs), limit, err)
						}

						b.StopTimer()
						leases = leases[:0]
						for _, e := range evs {
							leases = append(leases, outbox.Lease{EventID: e.ID, WorkerID: worker, Attempt: e.Attempts})
						}
						if _, err := repo.ReleaseLeaseBatch(ctx, worker, leases); err != nil {
							b.Fatal(err)
						}
						b.StartTimer()
					}
					b.StopTimer()
					reportPerEvent(b, limit)
				})
			}
		})
	}
}

// BenchmarkDeleteProcessed measures the janitor's batched purge.
func BenchmarkDeleteProcessed(b *testing.B) {
	for _, batch := range []int{100, 500, 2000} {
		b.Run(fmt.Sprintf("batch=%d", batch), func(b *testing.B) {
			repo, _, pool := newRepo(b)
			requireDurable(b, pool)

			seedBulk(b, pool, bulk{count: b.N * batch, typ: testType, attempts: 1,
				next: ago("2 hours"), lease: "NULL", processed: ago("1 hour"), dead: "NULL"})
			analyze(b, pool)

			ctx := context.Background()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				n, err := repo.DeleteProcessedBatch(ctx, 30*time.Minute, int32(batch))
				if err != nil || n != int64(batch) {
					b.Fatalf("deleted %d of %d rows (err %v)", n, batch, err)
				}
			}
			b.StopTimer()
			reportPerEvent(b, batch)
		})
	}
}
