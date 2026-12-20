//go:build integration

package outbox

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestConcurrency_NeverExceedsLimitAndClaimsOnlyFreeSlots(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	const limit, events = 3, 10

	for range events {
		e.seed(t, 5)
	}

	var inflight, peak atomic.Int32
	gate := make(chan struct{})

	w := e.newWorker(t, func(c *Config) { c.Concurrency = limit })
	w.RegisterHandler(testType, func(context.Context, []byte) error {
		cur := inflight.Add(1)
		for {
			p := peak.Load()
			if cur <= p || peak.CompareAndSwap(p, cur) {
				break
			}
		}
		<-gate
		inflight.Add(-1)
		return nil
	})
	startWorker(t, w)

	var once sync.Once
	open := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(open)

	require.Eventually(t, func() bool { return inflight.Load() == limit },
		10*time.Second, 10*time.Millisecond)

	require.Never(t, func() bool {
		return inflight.Load() > limit || e.countWhere("locked_by IS NOT NULL") != limit
	}, 300*time.Millisecond, 20*time.Millisecond,
		"handlers must stay at the limit, and only that many events may be leased")

	open()
	require.Eventually(t, func() bool { return e.countWhere("processed_at IS NOT NULL") == events },
		10*time.Second, 20*time.Millisecond)

	require.EqualValues(t, limit, peak.Load(), "the limit should be reached, and never exceeded")
}
