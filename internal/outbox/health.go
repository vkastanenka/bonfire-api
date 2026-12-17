package outbox

import (
	"sync"
	"time"

	"bonfire-api/internal/util"
)

const (
	defaultGateThreshold = 3
	defaultGateBase      = 2 * time.Second
	defaultGateMax       = 30 * time.Second
)

// claimGate stops a worker from claiming new events while it cannot record
// results. Without it, a worker whose result writes or lease renewals keep
// failing (a starved pool, a degraded connection) still claims at full speed,
// burning attempts of healthy events and running handlers whose outcome it can
// never record.
//
// After threshold consecutive failures the gate closes for an exponentially
// growing pause. When the pause ends it is half open: the worker may claim a
// single event, and only when idle, so one probe is in flight at a time. A
// successful write closes the loop and restores normal claiming.
type claimGate struct {
	threshold int
	base      time.Duration
	maxPause  time.Duration

	mu       sync.Mutex
	failures int
	until    time.Time
}

func newClaimGate(threshold int, base, maxPause time.Duration) *claimGate {
	return &claimGate{threshold: threshold, base: base, maxPause: maxPause}
}

// success records a database write that went through.
func (g *claimGate) success() {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.failures = 0
	g.until = time.Time{}
}

// failure records a failed database write. It reports whether the gate is now
// closed, for how long, and the number of consecutive failures.
func (g *claimGate) failure() (tripped bool, pause time.Duration, failures int) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.failures++
	if g.failures < g.threshold {
		return false, 0, g.failures
	}

	pause = util.Backoff(g.failures-g.threshold+1, g.base, g.maxPause)
	g.until = time.Now().Add(pause)
	return true, pause, g.failures
}

// check reports whether claiming is paused, or whether the worker may send a
// single probe claim.
func (g *claimGate) check() (paused, probe bool) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.failures < g.threshold {
		return false, false
	}
	if time.Now().Before(g.until) {
		return true, false
	}
	return false, true
}
