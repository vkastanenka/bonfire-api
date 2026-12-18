// Command outboxmutate measures how sensitive the outbox tests are. It removes
// one guard clause at a time from db/queries/outbox.sql, regenerates the sqlc
// code, runs the tests, and reports which tests noticed. The table goes to
// stdout and progress to stderr:
//
//	go run ./tools/outboxmutate > docs/outbox/mutation-table.md
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type mutant struct {
	id, query, desc string
	re, repl        string // regexp matching exactly once inside the query, and its literal replacement
}

// Guards are neutralised with "TRUE OR ..." instead of deleted, so every sqlc
// parameter stays in use and the generated Go signatures do not change.
var mutants = []mutant{
	{"M01", "OutboxEventRenewLease", "renew ignores the attempt fence",
		`AND attempts = @attempt::int`, `AND (TRUE OR attempts = @attempt::int)`},
	{"M02", "OutboxEventRenewLease", "renew ignores the owner fence",
		`AND locked_by = @worker_id::uuid`, `AND (TRUE OR locked_by = @worker_id::uuid)`},
	{"M03", "OutboxEventRenewLease", "renew can revive an expired lease",
		`AND lease_expires_at > now\(\)`, `AND TRUE`},
	{"M04", "OutboxEventMarkProcessed", "mark-processed ignores the attempt fence",
		`AND attempts = @attempt::int`, `AND (TRUE OR attempts = @attempt::int)`},
	{"M05", "OutboxEventMarkProcessed", "mark-processed ignores the owner fence",
		`AND locked_by = @worker_id::uuid`, `AND (TRUE OR locked_by = @worker_id::uuid)`},
	{"M06", "OutboxEventMarkProcessed", "mark-processed refuses an expired lease",
		`AND attempts = @attempt::int`, `AND attempts = @attempt::int AND lease_expires_at > now()`},
	{"M07", "OutboxEventRecordFailure", "fail ignores the attempt fence",
		`AND attempts = @attempt::int`, `AND (TRUE OR attempts = @attempt::int)`},
	{"M08", "OutboxEventRecordFailure", "fail ignores the owner fence",
		`AND locked_by = @worker_id::uuid`, `AND (TRUE OR locked_by = @worker_id::uuid)`},
	{"M09", "OutboxEventRecordFailure", "fail never dead-letters on exhausted attempts",
		`\s+OR\s+attempts >= max_attempts\s+THEN`, ` THEN`},
	{"M10", "OutboxEventRecordFailure", "fail ignores the retry delay",
		`now\(\) \+ make_interval\(secs => @retry_delay_seconds::float8\)`,
		`now() + make_interval(secs => 0 * @retry_delay_seconds::float8)`},
	{"M11", "OutboxEventReleaseLeaseBatch", "release ignores the attempt fence",
		`AND o\.attempts = l\.attempt`, `AND TRUE`},
	{"M12", "OutboxEventReleaseLeaseBatch", "release ignores the owner fence",
		`AND o\.locked_by = @worker_id::uuid`, `AND (TRUE OR o.locked_by = @worker_id::uuid)`},
	{"M13", "OutboxEventReleaseLeaseBatch", "release does not refund the attempt",
		`attempts = GREATEST\(o\.attempts - 1, 0\)`, `attempts = o.attempts`},
	{"M14", "OutboxEventClaimPending", "claim does not increment attempts (no fencing token)",
		`attempts = o\.attempts \+ 1`, `attempts = o.attempts`},
	{"M15", "OutboxEventClaimPending", "claim ignores exhausted attempts",
		`AND attempts < max_attempts`, `AND TRUE`},
	{"M16", "OutboxEventClaimPending", "claim ignores the event-type filter",
		`AND type = ANY \(\s*@types::text\[\]\s*\)`, `AND (TRUE OR type = ANY (@types::text[]))`},
	{"M17", "OutboxEventClaimPending", "claim waits on locked rows (no SKIP LOCKED)",
		`(?m)^(\s+)SKIP LOCKED\)`, `$1)`},
	{"M18", "OutboxEventClaimPending", "claim drops the FIFO ordering",
		`ORDER BY\s+next_attempt_at,\s+id\s+LIMIT`, `LIMIT`},
	{"M19", "OutboxEventDeadLetterExpiredExhausted", "sweep also takes live final attempts",
		`AND next_attempt_at <= now\(\)`, `AND TRUE`},
	{"M20", "OutboxEventDeadLetterExpiredExhausted", "sweep ignores the exhaustion condition",
		`AND attempts >= max_attempts`, `AND TRUE`},
	{"M21", "OutboxEventDeadLetterExpiredExhausted", "sweep waits on locked rows (no SKIP LOCKED)",
		`SKIP LOCKED\)`, `)`},
	{"M22", "OutboxEventDeleteProcessedBatch", "purge ignores the processed retention",
		`processed_at < now\(\) - make_interval\(secs => @retention_seconds::float8\)`,
		`(TRUE OR processed_at < now() - make_interval(secs => @retention_seconds::float8))`},
	{"M23", "OutboxEventDeleteDeadLetteredBatch", "purge ignores the dead-letter retention",
		`dead_lettered_at < now\(\) - make_interval\(secs => @retention_seconds::float8\)`,
		`(TRUE OR dead_lettered_at < now() - make_interval(secs => @retention_seconds::float8))`},
	{"M24", "OutboxEventDeleteProcessedBatch", "purge waits on locked rows (no SKIP LOCKED)",
		`SKIP LOCKED\)`, `)`},
}

var nameRe = regexp.MustCompile(`(?m)^-- name: (\w+)`)

// apply returns src with the mutation applied inside the mutant's query block.
func (m mutant) apply(src []byte) ([]byte, error) {
	locs := nameRe.FindAllSubmatchIndex(src, -1)
	for i, l := range locs {
		if string(src[l[2]:l[3]]) != m.query {
			continue
		}
		start, end := l[0], len(src)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}

		re := regexp.MustCompile(m.re)
		block := src[start:end]
		if n := len(re.FindAll(block, -1)); n != 1 {
			return nil, fmt.Errorf("pattern %q matched %d times in %s, want exactly 1 (did the query change?)", m.re, n, m.query)
		}

		out := append([]byte{}, src[:start]...)
		out = append(out, re.ReplaceAll(block, []byte(m.repl))...)
		return append(out, src[end:]...), nil
	}
	return nil, fmt.Errorf("query %s not found", m.query)
}

type result struct {
	m        mutant
	status   string // KILLED, SURVIVED, ERROR
	caught   []string
	subtests int
	note     string
}

func main() { os.Exit(run()) }

func run() int {
	only := flag.String("only", "", "comma-separated mutant id prefixes to run (default: all)")
	chaos := flag.Bool("chaos", false, "also run the slow chaos tests")
	doRestore := flag.Bool("restore", false, "restore outbox.sql from a crashed run's backup and exit")
	flag.Parse()

	root, err := findRoot()
	if err != nil {
		return fail(err)
	}
	var (
		dbDir     = filepath.Join(root, "db")
		queryFile = filepath.Join(dbDir, "queries", "outbox.sql")
		genFile   = filepath.Join(root, "internal", "db", "outbox.sql.go")
		backup    = filepath.Join(dbDir, ".outbox.sql.orig")
	)

	if *doRestore {
		orig, err := os.ReadFile(backup)
		if err != nil {
			return fail(fmt.Errorf("no backup to restore: %w", err))
		}
		if err := writeAndGenerate(context.Background(), dbDir, queryFile, orig); err != nil {
			return fail(err)
		}
		_ = os.Remove(backup)
		fmt.Fprintln(os.Stderr, "restored", queryFile)
		return 0
	}

	if _, err := os.Stat(backup); err == nil {
		return fail(fmt.Errorf("%s exists: a previous run did not finish; run with -restore first", backup))
	}

	orig, err := os.ReadFile(queryFile)
	if err != nil {
		return fail(err)
	}
	genBefore := hashFile(genFile)
	if err := os.WriteFile(backup, orig, 0o644); err != nil {
		return fail(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	defer func() {
		if err := writeAndGenerate(context.Background(), dbDir, queryFile, orig); err != nil {
			fmt.Fprintf(os.Stderr, "RESTORE FAILED: %v\nrestore by hand from %s\n", err, backup)
			return
		}
		_ = os.Remove(backup)
		if sha256.Sum256(mustRead(queryFile)) == sha256.Sum256(orig) && hashFile(genFile) == genBefore {
			fmt.Fprintln(os.Stderr, "restored: outbox.sql and the generated code match their pre-run state")
		} else {
			fmt.Fprintln(os.Stderr, "restored outbox.sql; the generated code differs from before the run (see git diff internal/db)")
		}
	}()

	// Baseline: regenerating the unmodified SQL must work and the suite must pass.
	fmt.Fprintln(os.Stderr, "baseline: regenerate and run the unmutated suite")
	if err := writeAndGenerate(ctx, dbDir, queryFile, orig); err != nil {
		return fail(err)
	}
	if hashFile(genFile) != genBefore {
		fmt.Fprintln(os.Stderr, "warning: regenerating the unmodified SQL changed internal/db/outbox.sql.go")
	}
	if o := goTest(ctx, root, *chaos); !o.pass {
		fmt.Fprintf(os.Stderr, "the unmutated suite does not pass, so results would be meaningless:\n%s\n", o.tail)
		return 1
	}

	var results []result
	for _, m := range mutants {
		if ctx.Err() != nil {
			break
		}
		if !selected(m.id, *only) {
			continue
		}
		fmt.Fprintf(os.Stderr, "%s %s ... ", m.id, m.desc)
		r := runMutant(ctx, root, dbDir, queryFile, orig, m, *chaos)
		fmt.Fprintln(os.Stderr, r.status)
		results = append(results, r)
	}

	printTable(results)
	if ctx.Err() != nil {
		return 130
	}
	return 0
}

func runMutant(ctx context.Context, root, dbDir, queryFile string, orig []byte, m mutant, chaos bool) result {
	r := result{m: m, status: "ERROR"}

	mutated, err := m.apply(orig)
	if err != nil {
		r.note = err.Error()
		return r
	}
	if err := writeAndGenerate(ctx, dbDir, queryFile, mutated); err != nil {
		r.note = "sqlc: " + firstLine(err.Error())
		return r
	}

	o := goTest(ctx, root, chaos)
	switch {
	case o.pass:
		r.status = "SURVIVED"
	case o.buildErr:
		r.note = "the mutated code did not build"
	case len(o.failed) > 0:
		r.status, r.caught, r.subtests = "KILLED", o.failed, o.subtests
	default:
		r.status, r.note = "KILLED", "crash or timeout: "+o.crash
	}
	return r
}

type outcome struct {
	pass, buildErr bool
	failed         []string // failing top-level tests
	subtests       int
	crash, tail    string
}

var failRe = regexp.MustCompile(`(?m)^\s*--- FAIL: (\S+)`)

func goTest(ctx context.Context, root string, chaos bool) outcome {
	args := []string{"test", "-tags", "integration", "-count=1", "-timeout", "6m"}
	if !chaos {
		args = append(args, "-skip", "TestChaos")
	}
	args = append(args, "./internal/outbox/")

	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()

	o := outcome{pass: err == nil, tail: tail(string(out), 3000)}
	if o.pass {
		return o
	}

	text := string(out)
	o.buildErr = strings.Contains(text, "[build failed]") || strings.Contains(text, "[setup failed]")

	seen := map[string]bool{}
	for _, m := range failRe.FindAllStringSubmatch(text, -1) {
		if strings.Contains(m[1], "/") {
			o.subtests++
		} else if !seen[m[1]] {
			seen[m[1]] = true
			o.failed = append(o.failed, m[1])
		}
	}
	sort.Strings(o.failed)

	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "panic:") || strings.Contains(line, "timed out") {
			o.crash = strings.TrimSpace(line)
			break
		}
	}
	return o
}

func printTable(rs []result) {
	killed := 0
	var survivors, errored []string
	for _, r := range rs {
		switch r.status {
		case "KILLED":
			killed++
		case "SURVIVED":
			survivors = append(survivors, r.m.id)
		default:
			errored = append(errored, r.m.id)
		}
	}

	fmt.Println("| # | Query | Mutation | Result | Caught by |")
	fmt.Println("|---|---|---|---|---|")
	for _, r := range rs {
		caught := r.note
		if len(r.caught) > 0 {
			names := r.caught
			if len(names) > 4 {
				names = append(append([]string{}, names[:4]...), fmt.Sprintf("+%d more", len(r.caught)-4))
			}
			caught = strings.Join(names, ", ")
			if r.subtests > 0 {
				caught += fmt.Sprintf(" (%d subtests)", r.subtests)
			}
		}
		fmt.Printf("| %s | %s | %s | %s | %s |\n", r.m.id, strings.TrimPrefix(r.m.query, "OutboxEvent"), r.m.desc, r.status, caught)
	}
	fmt.Printf("\n%d of %d mutants killed.", killed, len(rs))
	if len(survivors) > 0 {
		fmt.Printf(" Survivors: %s.", strings.Join(survivors, ", "))
	}
	if len(errored) > 0 {
		fmt.Printf(" Errors: %s.", strings.Join(errored, ", "))
	}
	fmt.Println()
}

// ---------------------------------------------------------------- helpers

func writeAndGenerate(ctx context.Context, dbDir, queryFile string, content []byte) error {
	if err := os.WriteFile(queryFile, content, 0o644); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "sqlc", "generate")
	cmd.Dir = dbDir
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func findRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("go.mod not found above the working directory")
		}
		dir = parent
	}
}

func selected(id, only string) bool {
	if only == "" {
		return true
	}
	for _, p := range strings.Split(only, ",") {
		if strings.HasPrefix(id, strings.TrimSpace(p)) {
			return true
		}
	}
	return false
}

func hashFile(path string) [32]byte {
	b, err := os.ReadFile(path)
	if err != nil {
		return [32]byte{}
	}
	return sha256.Sum256(b)
}

func mustRead(path string) []byte {
	b, _ := os.ReadFile(path)
	return b
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func tail(s string, n int) string {
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

func fail(err error) int {
	fmt.Fprintln(os.Stderr, "error:", err)
	return 1
}
