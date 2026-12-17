//go:build integration

package outbox_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const claimIndex = "idx_outbox_events_claim"

// ---------------------------------------------------------------- plan model

type planNode struct {
	NodeType        string     `json:"Node Type"`
	Relation        string     `json:"Relation Name"`
	Index           string     `json:"Index Name"`
	ActualRows      float64    `json:"Actual Rows"`
	Loops           float64    `json:"Actual Loops"`
	RemovedByFilter float64    `json:"Rows Removed by Filter"`
	SharedHit       float64    `json:"Shared Hit Blocks"`
	SharedRead      float64    `json:"Shared Read Blocks"`
	Plans           []planNode `json:"Plans"`
}

type planDoc struct {
	Plan          planNode `json:"Plan"`
	ExecutionTime float64  `json:"Execution Time"`
}

func (n planNode) walk(fn func(planNode)) {
	fn(n)
	for _, c := range n.Plans {
		c.walk(fn)
	}
}

func (d planDoc) summary() string {
	var b strings.Builder
	var rec func(n planNode, depth int)
	rec = func(n planNode, depth int) {
		if depth > 0 {
			b.WriteString(strings.Repeat("  ", depth))
		}
		b.WriteString(n.NodeType)
		if n.Index != "" {
			b.WriteString(" using ")
			b.WriteString(n.Index)
		}
		if n.Relation != "" {
			b.WriteString(" on ")
			b.WriteString(n.Relation)
		}
		fmt.Fprintf(&b, " (rows=%.0f", n.ActualRows)
		if n.RemovedByFilter > 0 {
			fmt.Fprintf(&b, ", removed by filter=%.0f", n.RemovedByFilter)
		}
		b.WriteString(")\n")
		for _, c := range n.Plans {
			rec(c, depth+1)
		}
	}
	rec(d.Plan, 0)
	return b.String()
}

// explain runs EXPLAIN ANALYZE on the production query text with real
// parameters. The statement really executes, so it runs in a transaction that
// is always rolled back, leaving the table unchanged for the next case.
func explain(t testing.TB, pool *pgxpool.Pool, q sqlQuery, vals map[string]any) planDoc {
	t.Helper()
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var raw []byte
	if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+q.SQL, q.args(t, vals)...).Scan(&raw); err != nil {
		t.Fatalf("%s: explain failed: %v", q.Name, err)
	}

	var docs []planDoc
	if err := json.Unmarshal(raw, &docs); err != nil || len(docs) != 1 {
		t.Fatalf("%s: cannot parse the plan (%v):\n%s", q.Name, err, raw)
	}
	return docs[0]
}

// requireIndexPlan asserts the plan reads the table through the given index, with
// no sequential scan of outbox_events and no sort. When maxRows is positive it
// also bounds the rows that index scan produced. It returns the index scan node.
func requireIndexPlan(t testing.TB, d planDoc, index string, maxRows float64) planNode {
	t.Helper()

	var scan *planNode
	d.Plan.walk(func(n planNode) {
		switch {
		case n.NodeType == "Seq Scan" && n.Relation == "outbox_events":
			t.Errorf("sequential scan on outbox_events")
		case strings.Contains(n.NodeType, "Sort"):
			t.Errorf("plan contains a %s node", n.NodeType)
		case strings.HasPrefix(n.NodeType, "Index") && n.Index == index:
			c := n
			scan = &c
		}
	})
	if scan == nil {
		t.Fatalf("plan does not read through %s:\n%s", index, d.summary())
	}
	if got := scan.ActualRows * scan.Loops; maxRows > 0 && got > maxRows {
		t.Errorf("index scan produced %.0f rows, want at most %.0f", got, maxRows)
	}
	if t.Failed() {
		t.Logf("plan:\n%s", d.summary())
	}
	return *scan
}

// ---------------------------------------------------------------- data

func planRows(t testing.TB) int {
	t.Helper()

	if s := os.Getenv("OUTBOX_PLAN_ROWS"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1000 {
			t.Fatalf("bad OUTBOX_PLAN_ROWS %q (want an integer >= 1000)", s)
		}
		return n
	}
	return 200_000
}

func ago(d string) string {
	return fmt.Sprintf("now() - interval '%s' - g * interval '1 millisecond'", d)
}

func ahead(d string) string {
	return fmt.Sprintf("now() + interval '%s' + g * interval '1 millisecond'", d)
}

type bulk struct {
	count                        int
	typ                          string
	attempts                     int
	locked                       bool
	next, lease, processed, dead string // SQL over g, the row number
}

// seedBulk inserts b.count rows with distinct, spread-out timestamps. The SQL
// fragments are constants from this file, never user input.
func seedBulk(t testing.TB, pool *pgxpool.Pool, b bulk) {
	t.Helper()
	if b.count == 0 {
		return
	}

	locked := "NULL"
	if b.locked {
		locked = "gen_random_uuid()"
	}
	q := fmt.Sprintf(`
INSERT INTO outbox_events(id, type, payload, max_attempts, attempts, locked_by,
    created_at, updated_at, next_attempt_at, lease_expires_at, processed_at, dead_lettered_at)
SELECT gen_random_uuid(), $1, '{"k":1}'::jsonb, 3, %d, %s,
    now() - interval '2 hours', now() - interval '2 hours', %s, %s, %s, %s
FROM generate_series(1, $2::int) AS g`,
		b.attempts, locked, b.next, b.lease, b.processed, b.dead)

	mustExec(t, pool, q, b.typ, b.count)
}

func analyze(t testing.TB, pool *pgxpool.Pool) {
	t.Helper()
	mustExec(t, pool, `VACUUM ANALYZE outbox_events`)
}

// seedMixedTable fills the table like a busy outbox that keeps a day of history:
// mostly finished rows, a sizable due backlog, and a little of everything else.
func seedMixedTable(t testing.TB, pool *pgxpool.Pool, n int) {
	t.Helper()
	frac := func(f float64) int { return int(float64(n) * f) }

	seedBulk(t, pool, bulk{count: frac(0.60), typ: testType, attempts: 1,
		next: ago("2 hours"), lease: "NULL", processed: ago("1 hour"), dead: "NULL"})
	seedBulk(t, pool, bulk{count: frac(0.05), typ: testType, attempts: 1,
		next: ago("2 hours"), lease: "NULL", processed: "NULL", dead: ago("1 hour")})
	seedBulk(t, pool, bulk{count: frac(0.25), typ: testType, attempts: 0, // due backlog
		next: ago("1 minute"), lease: "NULL", processed: "NULL", dead: "NULL"})
	seedBulk(t, pool, bulk{count: frac(0.05), typ: testType, attempts: 1, // waiting out a backoff
		next: ahead("1 hour"), lease: "NULL", processed: "NULL", dead: "NULL"})
	seedBulk(t, pool, bulk{count: frac(0.03), typ: testType, attempts: 1, locked: true, // live leases
		next: ahead("30 seconds"), lease: ahead("30 seconds"), processed: "NULL", dead: "NULL"})
	seedBulk(t, pool, bulk{count: frac(0.02), typ: testType, attempts: 3, locked: true, // final attempt, lapsed
		next: ago("1 minute"), lease: ago("1 minute"), processed: "NULL", dead: "NULL"})

	analyze(t, pool)

	if got, want := countWhere(t, pool, `processed_at IS NULL AND dead_lettered_at IS NULL
		AND attempts < max_attempts AND next_attempt_at <= now()`), frac(0.25); got != want {
		t.Fatalf("seeded %d due rows, want %d", got, want)
	}
}

// ---------------------------------------------------------------- tests

func logPlan(t *testing.T, label string, d planDoc, scan planNode) {
	t.Helper()
	t.Logf("%-24s via %-28s rows=%-5.0f removed-by-filter=%-7.0f exec=%.2fms buffers(hit/read)=%.0f/%.0f",
		label, scan.Index, scan.ActualRows*scan.Loops, scan.RemovedByFilter, d.ExecutionTime,
		d.Plan.SharedHit, d.Plan.SharedRead)
	t.Logf("plan:\n%s", d.summary())
}

// Every hot-path query must stay on its partial index, with the row order coming
// from the index rather than a sort, and must touch only as many rows as it
// returns. These run the production SQL, so changing a query or an index
// predicate in a way the planner cannot match fails here.
func TestPlans_UseIntendedIndexes(t *testing.T) {
	n := planRows(t)
	_, _, pool := newRepo(t)
	seedMixedTable(t, pool, n)
	qs := loadQueries(t)
	t.Logf("table: %d rows", n)

	claim := func(limit int32) map[string]any {
		return map[string]any{
			"types": []string{testType}, "limit_val": limit,
			"worker_id": uuid.New(), "lease_seconds": 30.0,
		}
	}

	cases := []struct {
		name    string
		query   string
		vals    map[string]any
		index   string
		maxRows float64
	}{
		{"claim 4", "OutboxEventClaimPending", claim(4), claimIndex, 4},
		{"claim 100", "OutboxEventClaimPending", claim(100), claimIndex, 100},
		{"sweep exhausted", "OutboxEventDeadLetterExpiredExhausted",
			map[string]any{"limit_val": int32(100)}, "idx_outbox_events_exhausted", 100},
		{"delete processed", "OutboxEventDeleteProcessedBatch",
			map[string]any{"retention_seconds": 1800.0, "limit_val": int32(500)}, "idx_outbox_events_cleanup", 500},
		{"delete dead-lettered", "OutboxEventDeleteDeadLetteredBatch",
			map[string]any{"retention_seconds": 1800.0, "limit_val": int32(500)}, "idx_outbox_events_dead", 500},
		{"oldest due", "OutboxEventOldestDue", map[string]any{}, claimIndex, 1},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q, ok := qs[c.query]
			if !ok {
				t.Fatalf("query %s not found", c.query)
			}
			d := explain(t, pool, q, c.vals)
			scan := requireIndexPlan(t, d, c.index, c.maxRows)
			logPlan(t, c.name, d, scan)
		})
	}
}

// Claims filter on event type, but no index covers it. If rows of a type no
// worker handles sit at the front of the queue, every claim reads past them.
// This measures that cost; it does not assert a budget. The result decides
// whether `type` ever needs indexing (see the README's mixed-version notes).
func TestPlan_ClaimWithUnhandledTypeBacklog(t *testing.T) {
	n := planRows(t)
	_, _, pool := newRepo(t)
	q := loadQueries(t)["OutboxEventClaimPending"]

	vals := map[string]any{
		"types": []string{testType}, "limit_val": int32(4),
		"worker_id": uuid.New(), "lease_seconds": 30.0,
	}

	// Finished history, plus a small backlog of events this worker handles.
	seedBulk(t, pool, bulk{count: n / 2, typ: testType, attempts: 1,
		next: ago("2 hours"), lease: "NULL", processed: ago("1 hour"), dead: "NULL"})
	seedBulk(t, pool, bulk{count: 1000, typ: testType, attempts: 0,
		next: ago("1 minute"), lease: "NULL", processed: "NULL", dead: "NULL"})
	analyze(t, pool)

	base := explain(t, pool, q, vals)
	baseScan := requireIndexPlan(t, base, claimIndex, 4)
	logPlan(t, "claim, no foreign rows", base, baseScan)
	if baseScan.RemovedByFilter != 0 {
		t.Errorf("baseline removed %.0f rows by filter, want 0", baseScan.RemovedByFilter)
	}

	// Rows of a type nobody here handles, due earlier than everything above.
	foreign := n / 4
	seedBulk(t, pool, bulk{count: foreign, typ: "unhandled.event", attempts: 0,
		next: ago("10 minutes"), lease: "NULL", processed: "NULL", dead: "NULL"})
	analyze(t, pool)

	after := explain(t, pool, q, vals)
	afterScan := requireIndexPlan(t, after, claimIndex, 0)
	logPlan(t, fmt.Sprintf("claim, %d foreign rows", foreign), after, afterScan)

	if afterScan.RemovedByFilter == 0 {
		t.Fatal("the scenario did not run: no rows were skipped by the type filter")
	}
	t.Logf("cost of %d unhandled due rows at the front of the queue: %.2fms -> %.2fms per claim (%.0f rows read and discarded)",
		foreign, base.ExecutionTime, after.ExecutionTime, afterScan.RemovedByFilter)
}
