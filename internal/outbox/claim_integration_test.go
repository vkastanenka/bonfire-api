//go:build integration

package outbox

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestClaim_ConcurrentWorkersNeverShareAnEvent verifies that competing workers
// using ClaimPending (SKIP LOCKED semantics) each receive distinct events with
// no duplicates or dropped work.
func TestClaim_ConcurrentWorkersNeverShareAnEvent(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	const events, workers = 60, 8

	// Seed pending events.
	for range events {
		e.seed(t, 5)
	}

	var (
		mu   sync.Mutex
		seen = make(map[uuid.UUID]int)
		wg   sync.WaitGroup
	)

	// Drain the queue across workers until no claimable events remain.
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()

			worker := uuid.New()
			for {
				evs, err := e.repo.ClaimPending(context.Background(), worker,
					testLease, []string{testType}, maxBatchSize)
				if err != nil {
					t.Errorf("claim: %v", err)
					return
				}
				if len(evs) == 0 {
					return
				}

				// Record claim counts under a mutex to detect any double-claims.
				mu.Lock()
				for _, ev := range evs {
					seen[ev.ID]++
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	require.Len(t, seen, events, "every seeded event should be claimed")
	for id, n := range seen {
		require.Equal(t, 1, n, "event %s claimed more than once", id)
	}
}

// TestClaim_LeaseIsExclusiveUntilExpiry verifies that an active lease blocks
// other workers, and that reclaiming after expiry bumps attempts and transfers
// ownership.
func TestClaim_LeaseIsExclusiveUntilExpiry(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	id := e.seed(t, 5)
	w1, w2 := uuid.New(), uuid.New()

	// Initial claim establishes attempt 1 and a non-nil lease deadline.
	first := e.claimOne(t, w1)
	require.Equal(t, id, first.ID)
	require.EqualValues(t, 1, first.Attempts)
	require.NotNil(t, first.LeaseExpiresAt)

	// Second worker cannot steal an unexpired lease.
	require.Empty(t, e.claim(t, w2, 1), "a live lease must not be claimable")

	// Force lease expiry so recovery can re-lease the event.
	e.expireLease(t, id)

	second := e.claimOne(t, w2)
	require.Equal(t, id, second.ID)
	require.EqualValues(t, 2, second.Attempts, "reclaim must bump the attempt")
	require.Equal(t, w2, *e.get(t, id).LockedBy)
}

// TestClaim_SkipsFinishedEvents verifies that events already processed or
// dead-lettered are never re-claimed even if attempts remain.
func TestClaim_SkipsFinishedEvents(t *testing.T) {
	t.Parallel()

	e := newEnv(t)

	// Both are due and have attempts left; only their finished state keeps them out.
	e.seedFinished(t, "processed_at", time.Minute)
	e.seedFinished(t, "dead_lettered_at", time.Minute)

	require.Empty(t, e.claim(t, uuid.New(), 5))
}
