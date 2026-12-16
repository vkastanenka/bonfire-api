//go:build integration

package outbox_test

import (
	"context"
	"testing"
	"time"
)

// TestHarness_SeedProducesEveryState guards the state factory. The L2 matrix is
// only meaningful if each seeded row really is in the state it claims.
func TestHarness_SeedProducesEveryState(t *testing.T) {
	_, _, pool := newRepo(t)

	for _, st := range allStates {
		t.Run(st.String(), func(t *testing.T) {
			s := seed(t, pool, st)
			r := getRow(t, pool, s.ID)
			now := dbNow(t, pool)

			locked := r.LockedBy != nil
			wantLocked := st == stateLeasedLive || st == stateLeasedExpired ||
				st == stateFinalLive || st == stateFinalExpired
			if locked != wantLocked {
				t.Fatalf("locked = %v, want %v", locked, wantLocked)
			}

			if locked {
				if *r.LockedBy != s.Worker {
					t.Fatalf("locked_by = %s, want %s", *r.LockedBy, s.Worker)
				}
				if r.LeaseExpiresAt == nil || !r.LeaseExpiresAt.Equal(r.NextAttemptAt) {
					t.Fatalf("lease_expires_at %v must equal next_attempt_at %v", r.LeaseExpiresAt, r.NextAttemptAt)
				}
			}

			switch st {
			case statePending:
				if r.Attempts != 0 || r.NextAttemptAt.After(now) {
					t.Fatalf("pending must have 0 attempts and be due: %+v", r)
				}
			case stateBackoff:
				if r.Attempts != 1 || !r.NextAttemptAt.After(now) {
					t.Fatalf("backoff must be in the future with 1 attempt: %+v", r)
				}
			case stateLeasedLive, stateFinalLive:
				if !r.LeaseExpiresAt.After(now) {
					t.Fatalf("lease must be live: %+v", r)
				}
			case stateLeasedExpired, stateFinalExpired:
				if r.LeaseExpiresAt.After(now) {
					t.Fatalf("lease must be expired: %+v", r)
				}
			case stateProcessed:
				if r.ProcessedAt == nil || r.DeadLetteredAt != nil {
					t.Fatalf("processed state wrong: %+v", r)
				}
			case stateDeadLettered:
				if r.DeadLetteredAt == nil || r.ProcessedAt != nil {
					t.Fatalf("dead-lettered state wrong: %+v", r)
				}
			}

			if (st == stateFinalLive || st == stateFinalExpired) && r.Attempts != r.MaxAttempts {
				t.Fatalf("final states must have attempts == max_attempts: %+v", r)
			}
		})
	}
}

// TestHarness_RepositoryClaim proves the real Repository works against the
// migrated template: it claims only the due row of a registered type.
func TestHarness_RepositoryClaim(t *testing.T) {
	repo, _, pool := newRepo(t)

	due := seed(t, pool, statePending)
	seed(t, pool, stateBackoff)                    // not due
	seedType(t, pool, statePending, "other.event") // unregistered type
	seed(t, pool, stateProcessed)                  // terminal

	worker := due.Worker
	events, err := repo.ClaimPending(context.Background(), worker, 30*time.Second, []string{testType}, 10)
	if err != nil {
		t.Fatalf("ClaimPending: %v", err)
	}
	if len(events) != 1 || events[0].ID != due.ID {
		t.Fatalf("claimed %d events, want exactly the due one", len(events))
	}

	got := events[0]
	if got.Attempts != 1 {
		t.Fatalf("attempts = %d, want 1", got.Attempts)
	}

	r := getRow(t, pool, due.ID)
	if r.LockedBy == nil || *r.LockedBy != worker {
		t.Fatalf("locked_by = %v, want %s", r.LockedBy, worker)
	}
	if r.LeaseExpiresAt == nil || !r.LeaseExpiresAt.Equal(r.NextAttemptAt) {
		t.Fatalf("claim must set lease_expires_at == next_attempt_at: %+v", r)
	}
}
