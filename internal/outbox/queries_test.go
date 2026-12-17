package outbox_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

type sqlParam struct{ Name, Cast string }

// sqlQuery is one query from db/queries/outbox.sql, converted to plain
// PostgreSQL: comments removed, @name and sqlc.narg('name') renumbered to $n.
type sqlQuery struct {
	Name   string
	SQL    string
	Params []sqlParam // index i is $i+1
}

var (
	paramRe = regexp.MustCompile(`sqlc\.narg\('([a-z_]+)'\)|@([a-z_]+)`)
	castRe  = regexp.MustCompile(`^::([a-z0-9_]+(?:\[\])?)`)
)

func moduleRoot(t testing.TB) string {
	t.Helper()

	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the working directory")
		}
		dir = parent
	}
}

func loadQueries(t testing.TB) map[string]sqlQuery {
	t.Helper()

	path := filepath.Join(moduleRoot(t), "db", "queries", "outbox.sql")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	bodies := map[string]*strings.Builder{}
	var order []string
	var cur *strings.Builder
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(trimmed, "-- name:"); ok {
			name := strings.Fields(rest)[0]
			cur = &strings.Builder{}
			bodies[name] = cur
			order = append(order, name)
			continue
		}
		if cur == nil || strings.HasPrefix(trimmed, "--") {
			continue
		}
		cur.WriteString(line)
		cur.WriteByte('\n')
	}

	out := make(map[string]sqlQuery, len(order))
	for _, name := range order {
		raw := bodies[name].String()

		index := map[string]int{}
		var params []sqlParam
		var sb strings.Builder
		last := 0

		for _, m := range paramRe.FindAllStringSubmatchIndex(raw, -1) {
			var pname string
			if m[2] >= 0 {
				pname = raw[m[2]:m[3]]
			} else {
				pname = raw[m[4]:m[5]]
			}

			n, seen := index[pname]
			if !seen {
				params = append(params, sqlParam{Name: pname})
				n = len(params)
				index[pname] = n
			}
			if c := castRe.FindStringSubmatch(raw[m[1]:]); c != nil && params[n-1].Cast == "" {
				params[n-1].Cast = c[1]
			}

			sb.WriteString(raw[last:m[0]])
			sb.WriteByte('$')
			sb.WriteString(strconv.Itoa(n))
			last = m[1]
		}
		sb.WriteString(raw[last:])

		out[name] = sqlQuery{Name: name, SQL: sb.String(), Params: params}
	}
	return out
}

// args orders vals to match the query's parameters and fails on any mismatch.
func (q sqlQuery) args(t testing.TB, vals map[string]any) []any {
	t.Helper()

	out := make([]any, len(q.Params))
	for i, p := range q.Params {
		v, ok := vals[p.Name]
		if !ok {
			t.Fatalf("%s: no value for parameter %q", q.Name, p.Name)
		}
		out[i] = v
	}
	if len(vals) != len(q.Params) {
		t.Fatalf("%s: got %d values for %d parameters", q.Name, len(vals), len(q.Params))
	}
	return out
}

var allQueryNames = []string{
	"OutboxEventCreate", "OutboxEventCreateBatch", "OutboxEventClaimPending",
	"OutboxEventRenewLease", "OutboxEventReleaseLeaseBatch", "OutboxEventMarkProcessed",
	"OutboxEventRecordFailure", "OutboxEventDeadLetterExpiredExhausted",
	"OutboxEventDeleteProcessedBatch", "OutboxEventDeleteDeadLetteredBatch", "OutboxEventOldestDue",
}

// If the loader breaks silently, the plan tests would pass against nothing.
func TestQueries_ParseEveryQuery(t *testing.T) {
	qs := loadQueries(t)

	if len(qs) != len(allQueryNames) {
		t.Errorf("parsed %d queries, want %d (a query was added or removed: update allQueryNames)", len(qs), len(allQueryNames))
	}
	for _, name := range allQueryNames {
		q, ok := qs[name]
		if !ok {
			t.Errorf("query %s not found", name)
			continue
		}
		if strings.TrimSpace(q.SQL) == "" {
			t.Errorf("%s: empty SQL", name)
		}
		if strings.Contains(q.SQL, "@") || strings.Contains(q.SQL, "sqlc.") {
			t.Errorf("%s: parameter left unconverted:\n%s", name, q.SQL)
		}
		for _, p := range q.Params {
			if p.Cast == "" {
				t.Errorf("%s: parameter %q has no explicit cast", name, p.Name)
			}
		}
	}
}

// G11: every timestamp the outbox writes or compares comes from the database
// clock. A timestamp parameter would reintroduce cross-instance clock skew.
func TestQueries_UseOnlyDatabaseClock(t *testing.T) {
	qs := loadQueries(t)

	for name, q := range qs {
		for _, p := range q.Params {
			if strings.HasPrefix(p.Cast, "timestamp") || p.Cast == "date" || strings.HasSuffix(p.Name, "_at") {
				t.Errorf("%s takes %q (%s) as a parameter; timestamps must come from the database clock",
					name, p.Name, p.Cast)
			}
		}
	}

	for _, name := range allQueryNames {
		if strings.HasPrefix(name, "OutboxEventCreate") {
			continue // creation stamps rows through column defaults
		}
		if !strings.Contains(qs[name].SQL, "now()") {
			t.Errorf("%s no longer reads now(); where does its time come from?", name)
		}
	}
}
