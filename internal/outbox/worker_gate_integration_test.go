//go:build integration

package outbox_test

import (
	"sync/atomic"
	"testing"
	"time"

	"bonfire-api/internal/outbox"
)

func TestWorker_QuarantinesItselfWhileResultsCannotBeRecorded(t *testing.T) {
	logs := captureLogs(t)
	noLeaks(t)
	repo, _, pool := newRepo(t)
	led := newExecLedger(t)
	ids := createEvents(t, repo, testType, 40)

	var broken atomic.Bool
	broken.Store(true)
	fault := func(int) error {
		if broken.Load() {
			return errDB
		}
		return nil
	}
	store := &faultStore{Repository: repo, markErr: fault, failErr: fault}

	cfg := outbox.ConfigWithGate(fastCfg(), 3, 400*time.Millisecond, 400*time.Millisecond)
	startFaultWorker(t, store, cfg, map[string]outbox.Handler{testType: led.succeed()})

	waitForLog(t, logs, "paused claiming", 5*time.Second)
	time.Sleep(1500 * time.Millisecond) // time for several probes, all of which fail

	executed := 0
	for _, id := range ids {
		executed += len(led.infos(id))
	}
	// Without the gate, the worker would run all 40 events within milliseconds.
	// With it: the first batch, a few claims before the threshold tripped, and a
	// probe every pause.
	if executed >= 25 {
		t.Fatalf("%d executions while results could not be recorded; the worker kept claiming", executed)
	}
	if n := countWhere(t, pool, `processed_at IS NOT NULL`); n != 0 {
		t.Fatalf("%d events processed during the outage", n)
	}

	broken.Store(false)
	waitTerminal(t, pool, ids, 30*time.Second) // the next probe succeeds and claiming resumes
}
