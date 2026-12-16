//go:build integration

package outbox_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"bonfire-api/internal/outbox"

	"github.com/google/uuid"
)

func TestWorker_ProcessesEvents(t *testing.T) {
	noLeaks(t)
	repo, _, pool := newRepo(t)
	led := newExecLedger(t)
	ids := createEvents(t, repo, testType, 20)

	startWorker(t, repo, fastCfg(), map[string]outbox.Handler{testType: led.succeed()})
	waitTerminal(t, pool, ids, 10*time.Second)

	for _, id := range ids {
		r := getRow(t, pool, id)
		if r.ProcessedAt == nil || r.DeadLetteredAt != nil || r.Attempts != 1 ||
			r.LockedBy != nil || r.LeaseExpiresAt != nil {
			t.Errorf("event %s not cleanly processed: %+v", id, r)
		}
		if got := led.attempts(id); !reflect.DeepEqual(got, []int32{1}) {
			t.Errorf("event %s executed with attempts %v, want [1]", id, got)
		}
	}
}

// With a one-hour poll interval the only thing that can pick up the rest of a
// backlog is the slot-release wakeup. This proves the wake and backlog logic.
func TestWorker_DrainsBacklogWithoutWaitingForPoll(t *testing.T) {
	noLeaks(t)
	repo, _, pool := newRepo(t)
	ids := createEvents(t, repo, testType, 200)

	cfg := fastCfg()
	cfg.PollInterval = time.Hour
	cfg.SweepInterval = time.Hour

	var cur, peak atomic.Int32
	handler := func(context.Context, []byte) error {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(2 * time.Millisecond) // keep slots busy so completions must wake the poller
		cur.Add(-1)
		return nil
	}

	startWorker(t, repo, cfg, map[string]outbox.Handler{testType: handler})
	waitTerminal(t, pool, ids, 20*time.Second)

	if p := peak.Load(); p > int32(cfg.Concurrency) {
		t.Errorf("peak concurrency %d exceeded the limit %d", p, cfg.Concurrency)
	} else if p < 2 {
		t.Errorf("peak concurrency %d; handlers never overlapped", p)
	}
}

// A handler that fails twice then succeeds. Also pins the EventInfo contract
// handlers rely on for idempotency keys: stable id, attempts counting up.
func TestWorker_RetriesThenSucceeds(t *testing.T) {
	noLeaks(t)
	repo, _, pool := newRepo(t)
	led := newExecLedger(t)
	ids := createEvents(t, repo, testType, 1)

	handler := func(ctx context.Context, _ []byte) error {
		if led.record(ctx).Attempt < 3 {
			return errors.New("transient")
		}
		return nil
	}

	startWorker(t, repo, fastCfg(), map[string]outbox.Handler{testType: handler})
	waitTerminal(t, pool, ids, 10*time.Second)

	id := ids[0]
	if got := led.attempts(id); !reflect.DeepEqual(got, []int32{1, 2, 3}) {
		t.Fatalf("attempts = %v, want [1 2 3]", got)
	}
	for _, info := range led.infos(id) {
		if info.ID != id || info.Type != testType || info.TraceID == nil || *info.TraceID != "trace-1" {
			t.Errorf("EventInfo = %+v, want id %s type %s trace-1", info, id, testType)
		}
	}

	r := getRow(t, pool, id)
	if r.ProcessedAt == nil || r.Attempts != 3 {
		t.Fatalf("row = %+v, want processed after 3 attempts", r)
	}
	// last_error is deliberately kept after a later success, as failure history.
	if r.LastError == nil || *r.LastError != "transient" {
		t.Errorf("last_error = %v, want the earlier failure kept", r.LastError)
	}
}

func TestWorker_ExhaustedAttemptsDeadLetter(t *testing.T) {
	noLeaks(t)
	repo, _, pool := newRepo(t)
	led := newExecLedger(t)
	three := int32(3)
	ids := createEvents(t, repo, testType, 1, outbox.NewOptions{MaxAttempts: &three})

	handler := func(ctx context.Context, _ []byte) error {
		led.record(ctx)
		return errors.New("always fails")
	}

	startWorker(t, repo, fastCfg(), map[string]outbox.Handler{testType: handler})
	waitTerminal(t, pool, ids, 10*time.Second)

	if got := led.attempts(ids[0]); !reflect.DeepEqual(got, []int32{1, 2, 3}) {
		t.Fatalf("attempts = %v, want [1 2 3]", got)
	}
	r := getRow(t, pool, ids[0])
	if r.DeadLetteredAt == nil || r.ProcessedAt != nil || r.Attempts != 3 ||
		r.LockedBy != nil || r.LastError == nil || *r.LastError != "always fails" {
		t.Fatalf("row = %+v, want dead-lettered after 3 attempts with the handler's error", r)
	}
}

type wrongShape struct {
	N int `json:"n"`
}

// Permanent failures skip the retry budget and dead-letter on attempt one.
func TestWorker_PermanentFailuresDeadLetterImmediately(t *testing.T) {
	cases := []struct {
		name    string
		payload any
		handler func(*testing.T) outbox.Handler
	}{
		{"ErrFatal", map[string]int{"i": 1}, func(*testing.T) outbox.Handler {
			return func(context.Context, []byte) error { return fmt.Errorf("%w: unrecoverable", outbox.ErrFatal) }
		}},
		{"ErrInvalidHandlerPayload", map[string]int{"i": 1}, func(*testing.T) outbox.Handler {
			return func(context.Context, []byte) error {
				return fmt.Errorf("%w: bad shape", outbox.ErrInvalidHandlerPayload)
			}
		}},
		// End to end through BindHandler: a payload that cannot decode into the
		// handler's type must dead-letter without running the handler body.
		{"BindHandler decode failure", map[string]string{"n": "not-a-number"}, func(t *testing.T) outbox.Handler {
			return outbox.BindHandler[wrongShape](func(context.Context, wrongShape) error {
				t.Error("handler body ran for an undecodable payload")
				return nil
			})
		}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			noLeaks(t)
			repo, _, pool := newRepo(t)

			ev, err := outbox.New(testType, "", c.payload)
			if err != nil {
				t.Fatal(err)
			}
			if err := repo.Create(context.Background(), ev); err != nil {
				t.Fatal(err)
			}

			startWorker(t, repo, fastCfg(), map[string]outbox.Handler{testType: c.handler(t)})
			waitTerminal(t, pool, []uuid.UUID{ev.ID}, 10*time.Second)

			r := getRow(t, pool, ev.ID)
			if r.DeadLetteredAt == nil || r.Attempts != 1 || r.LastError == nil {
				t.Fatalf("row = %+v, want dead-lettered on attempt 1 with last_error", r)
			}
		})
	}
}

// Panics are recovered, logged with a stack, and retried like any other failure.
func TestWorker_PanicIsRecoveredAndRetried(t *testing.T) {
	logs := captureLogs(t) // first, so its restore runs after the worker stops
	noLeaks(t)
	repo, _, pool := newRepo(t)
	led := newExecLedger(t)
	ids := createEvents(t, repo, testType, 1)

	handler := func(ctx context.Context, _ []byte) error {
		if led.record(ctx).Attempt == 1 {
			panic("boom")
		}
		return nil
	}

	startWorker(t, repo, fastCfg(), map[string]outbox.Handler{testType: handler})
	waitTerminal(t, pool, ids, 10*time.Second)

	r := getRow(t, pool, ids[0])
	if r.ProcessedAt == nil || r.Attempts != 2 {
		t.Fatalf("row = %+v, want processed on attempt 2 after the panic", r)
	}
	if r.LastError == nil || !strings.Contains(*r.LastError, "panic during execution: boom") {
		t.Errorf("last_error = %v, want the panic recorded", r.LastError)
	}
	if out := logs.String(); !strings.Contains(out, "recovered from panic") || !strings.Contains(out, "stack=") {
		t.Error("expected a recovered-panic log with a stack trace")
	}
}

// A worker never touches event types it has no handler for, so mixed-version
// fleets sharing one table cannot dead-letter each other's events.
func TestWorker_LeavesUnregisteredTypesAlone(t *testing.T) {
	noLeaks(t)
	repo, _, pool := newRepo(t)
	led := newExecLedger(t)

	foreign := createEvents(t, repo, "other.event", 3)
	mine := createEvents(t, repo, testType, 3)

	cfg := fastCfg()
	startWorker(t, repo, cfg, map[string]outbox.Handler{testType: led.succeed()})
	waitTerminal(t, pool, mine, 10*time.Second)

	// Negative assertion: give a buggy worker several polls to wrongly claim them.
	time.Sleep(6 * cfg.PollInterval)

	for _, id := range foreign {
		r := getRow(t, pool, id)
		if r.Attempts != 0 || r.LockedBy != nil || r.ProcessedAt != nil || r.DeadLetteredAt != nil {
			t.Errorf("event of an unregistered type was touched: %+v", r)
		}
	}
}

func TestWorker_LifecyclePanics(t *testing.T) {
	noLeaks(t)
	repo, _, _ := newRepo(t)
	w := startWorker(t, repo, fastCfg(), map[string]outbox.Handler{testType: noopHandler})

	mustPanic(t, "RegisterHandler after Start", func() { w.RegisterHandler("late", noopHandler) })
	mustPanic(t, "second Start", func() { w.Start(context.Background()) })
}
