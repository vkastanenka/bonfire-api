package outbox

import (
	"testing"
	"time"
)

func TestClaimGate(t *testing.T) {
	g := newClaimGate(3, time.Hour, time.Hour)

	for range 2 {
		if tripped, _, _ := g.failure(); tripped {
			t.Fatal("tripped before the threshold")
		}
	}
	if paused, probe := g.check(); paused || probe {
		t.Fatalf("gate engaged below the threshold: paused=%v probe=%v", paused, probe)
	}

	tripped, pause, n := g.failure()
	if !tripped || n != 3 || pause < 30*time.Minute || pause >= time.Hour {
		t.Fatalf("failure = (%v, %v, %d), want tripped with a pause in [30m, 1h)", tripped, pause, n)
	}
	if paused, _ := g.check(); !paused {
		t.Fatal("gate should be paused")
	}

	g.success()
	if paused, probe := g.check(); paused || probe {
		t.Fatal("a successful write must reset the gate")
	}
}

func TestClaimGate_HalfOpenAfterPause(t *testing.T) {
	g := newClaimGate(1, 2*time.Nanosecond, 2*time.Nanosecond)
	g.failure()
	time.Sleep(5 * time.Millisecond)

	paused, probe := g.check()
	if paused || !probe {
		t.Fatalf("check = (paused=%v, probe=%v), want a probe once the pause ended", paused, probe)
	}
}
