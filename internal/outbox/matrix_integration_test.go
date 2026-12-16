//go:build integration

package outbox_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"bonfire-api/internal/outbox"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	leaseFor   = 30 * time.Second
	retryDelay = 10 * time.Second
	timeTol    = 5 * time.Second
)

func only(states ...state) map[state]bool {
	m := make(map[state]bool, len(states))
	for _, s := range states {
		m[s] = true
	}
	return m
}

// heldStates are the four states where a worker holds a lease (live or lapsed,
// final attempt or not) and has not been fenced out.
var heldStates = []state{stateLeasedLive, stateLeasedExpired, stateFinalLive, stateFinalExpired}

// approxFromNow fails unless ts is within timeTol of dbNow()+d.
func approxFromNow(t *testing.T, pool *pgxpool.Pool, name string, ts *time.Time, d time.Duration) {
	t.Helper()
	if ts == nil {
		t.Errorf("%s is NULL, want ~now%+v", name, d)
		return
	}
	want := dbNow(t, pool).Add(d)
	if diff := ts.Sub(want); diff < -timeTol || diff > timeTol {
		t.Errorf("%s = %v, want within %v of %v", name, ts, timeTol, want)
	}
}

type opCase struct {
	name    string
	applies map[state]bool
	// run performs the operation and reports whether it took effect. Errors other
	// than ErrLeaseLost fail the test inside run.
	run func(t *testing.T, repo *outbox.Repository, s seeded) bool
	// check asserts postconditions on a row the operation applied to.
	check func(t *testing.T, pool *pgxpool.Pool, s seeded, before, after row)
}

func leaseErr(t *testing.T, err error) bool {
	t.Helper()
	switch {
	case err == nil:
		return true
	case errors.Is(err, outbox.ErrLeaseLost):
		return false
	default:
		t.Fatalf("unexpected error: %v", err)
		return false
	}
}

func matrixOps() []opCase {
	ctx := context.Background()
	claimer := uuid.New()

	assertLeaseCleared := func(t *testing.T, after row) {
		t.Helper()
		if after.LockedBy != nil || after.LeaseExpiresAt != nil {
			t.Errorf("lease must be cleared: locked_by=%v lease_expires_at=%v", after.LockedBy, after.LeaseExpiresAt)
		}
	}

	return []opCase{
		{
			name:    "Claim",
			applies: only(statePending, stateLeasedExpired),
			run: func(t *testing.T, repo *outbox.Repository, s seeded) bool {
				evs, err := repo.ClaimPending(ctx, claimer, leaseFor, []string{testType}, 10)
				if err != nil {
					t.Fatalf("ClaimPending: %v", err)
				}
				if len(evs) > 0 && (len(evs) != 1 || evs[0].ID != s.ID) {
					t.Fatalf("claimed unexpected events: %d", len(evs))
				}
				return len(evs) == 1
			},
			check: func(t *testing.T, pool *pgxpool.Pool, s seeded, before, after row) {
				if after.Attempts != before.Attempts+1 {
					t.Errorf("attempts = %d, want %d", after.Attempts, before.Attempts+1)
				}
				if after.LockedBy == nil || *after.LockedBy != claimer {
					t.Errorf("locked_by = %v, want %s", after.LockedBy, claimer)
				}
				if after.LeaseExpiresAt == nil || !after.LeaseExpiresAt.Equal(after.NextAttemptAt) {
					t.Errorf("lease_expires_at %v must equal next_attempt_at %v", after.LeaseExpiresAt, after.NextAttemptAt)
				}
				approxFromNow(t, pool, "lease_expires_at", after.LeaseExpiresAt, leaseFor)
			},
		},
		{
			name:    "Renew",
			applies: only(stateLeasedLive, stateFinalLive),
			run: func(t *testing.T, repo *outbox.Repository, s seeded) bool {
				return leaseErr(t, repo.RenewLease(ctx, s.lease(), leaseFor))
			},
			check: func(t *testing.T, pool *pgxpool.Pool, s seeded, before, after row) {
				if after.Attempts != before.Attempts {
					t.Errorf("renew must not change attempts: %d -> %d", before.Attempts, after.Attempts)
				}
				if after.LockedBy == nil || *after.LockedBy != s.Worker {
					t.Errorf("renew must keep the owner, got %v", after.LockedBy)
				}
				if after.LeaseExpiresAt == nil || !after.LeaseExpiresAt.Equal(after.NextAttemptAt) {
					t.Errorf("lease_expires_at %v must equal next_attempt_at %v", after.LeaseExpiresAt, after.NextAttemptAt)
				}
				approxFromNow(t, pool, "lease_expires_at", after.LeaseExpiresAt, leaseFor)
			},
		},
		{
			name:    "Release",
			applies: only(heldStates...),
			run: func(t *testing.T, repo *outbox.Repository, s seeded) bool {
				n, err := repo.ReleaseLeaseBatch(ctx, s.Worker, []outbox.Lease{s.lease()})
				if err != nil {
					t.Fatalf("ReleaseLeaseBatch: %v", err)
				}
				return n == 1
			},
			check: func(t *testing.T, pool *pgxpool.Pool, s seeded, before, after row) {
				if after.Attempts != before.Attempts-1 {
					t.Errorf("release must refund one attempt: %d -> %d", before.Attempts, after.Attempts)
				}
				assertLeaseCleared(t, after)
				approxFromNow(t, pool, "next_attempt_at", &after.NextAttemptAt, 0)
			},
		},
		{
			// By design MarkProcessed has no lease-expiry guard: finished work is
			// recorded unless the row was reclaimed or swept. The *-expired states
			// therefore apply.
			name:    "MarkProcessed",
			applies: only(heldStates...),
			run: func(t *testing.T, repo *outbox.Repository, s seeded) bool {
				latency, err := repo.MarkProcessed(ctx, s.lease())
				applied := leaseErr(t, err)
				if applied && (latency < 59*time.Minute || latency > 61*time.Minute) {
					t.Errorf("latency = %v, want ~1h (rows are created an hour ago)", latency)
				}
				return applied
			},
			check: func(t *testing.T, pool *pgxpool.Pool, s seeded, before, after row) {
				approxFromNow(t, pool, "processed_at", after.ProcessedAt, 0)
				if after.DeadLetteredAt != nil {
					t.Errorf("processed row must not be dead-lettered")
				}
				assertLeaseCleared(t, after)
			},
		},
		{
			// Retry unless attempts are exhausted; final-attempt states dead-letter.
			name:    "Fail",
			applies: only(heldStates...),
			run: func(t *testing.T, repo *outbox.Repository, s seeded) bool {
				dl, err := repo.Fail(ctx, s.lease(), outbox.Failure{Err: errors.New("handler failed"), RetryDelay: retryDelay})
				applied := leaseErr(t, err)
				if applied && dl != (s.Attempt >= s.MaxAttempts) {
					t.Errorf("deadLettered = %v with attempt %d/%d", dl, s.Attempt, s.MaxAttempts)
				}
				return applied
			},
			check: func(t *testing.T, pool *pgxpool.Pool, s seeded, before, after row) {
				assertLeaseCleared(t, after)
				if after.LastError == nil || *after.LastError != "handler failed" {
					t.Errorf("last_error = %v", after.LastError)
				}
				if before.Attempts >= before.MaxAttempts {
					approxFromNow(t, pool, "dead_lettered_at", after.DeadLetteredAt, 0)
					return
				}
				if after.DeadLetteredAt != nil {
					t.Errorf("must retry, not dead-letter")
				}
				approxFromNow(t, pool, "next_attempt_at", &after.NextAttemptAt, retryDelay)
			},
		},
		{
			name:    "FailPermanent",
			applies: only(heldStates...),
			run: func(t *testing.T, repo *outbox.Repository, s seeded) bool {
				dl, err := repo.Fail(ctx, s.lease(), outbox.Failure{Err: errors.New("fatal"), Permanent: true, RetryDelay: retryDelay})
				applied := leaseErr(t, err)
				if applied && !dl {
					t.Errorf("permanent failure must dead-letter")
				}
				return applied
			},
			check: func(t *testing.T, pool *pgxpool.Pool, s seeded, before, after row) {
				assertLeaseCleared(t, after)
				approxFromNow(t, pool, "dead_lettered_at", after.DeadLetteredAt, 0)
			},
		},
		{
			// Sweeps only final attempts whose lease lapsed. A live final attempt is
			// never touched.
			name:    "SweepExhausted",
			applies: only(stateFinalExpired),
			run: func(t *testing.T, repo *outbox.Repository, s seeded) bool {
				evs, err := repo.DeadLetterExhausted(ctx, 100)
				if err != nil {
					t.Fatalf("DeadLetterExhausted: %v", err)
				}
				if len(evs) > 0 && (len(evs) != 1 || evs[0].ID != s.ID) {
					t.Fatalf("swept unexpected events: %d", len(evs))
				}
				return len(evs) == 1
			},
			check: func(t *testing.T, pool *pgxpool.Pool, s seeded, before, after row) {
				assertLeaseCleared(t, after)
				if after.Attempts != before.Attempts {
					t.Errorf("sweep must not change attempts")
				}
				if after.LastError == nil || *after.LastError != "lease expired on final attempt" {
					t.Errorf("last_error = %v", after.LastError)
				}
				approxFromNow(t, pool, "dead_lettered_at", after.DeadLetteredAt, 0)
			},
		},
	}
}

// TestMatrix runs every operation against every state. Rows an operation should
// not touch must be left exactly as they were.
func TestMatrix(t *testing.T) {
	for _, op := range matrixOps() {
		t.Run(op.name, func(t *testing.T) {
			for _, st := range allStates {
				t.Run(st.String(), func(t *testing.T) {
					repo, _, pool := newRepo(t)
					s := seed(t, pool, st)
					before := getRow(t, pool, s.ID)

					applied := op.run(t, repo, s)
					after := getRow(t, pool, s.ID)

					if want := op.applies[st]; applied != want {
						t.Fatalf("applied = %v, want %v", applied, want)
					}

					if !applied {
						if !reflect.DeepEqual(before, after) {
							t.Fatalf("row changed although the operation did not apply:\nbefore %+v\nafter  %+v", before, after)
						}
						return
					}

					op.check(t, pool, s, before, after)
				})
			}
		})
	}
}

// TestMatrix_Delete covers retention deletes. Only terminal rows of the matching
// kind and age are removed.
func TestMatrix_Delete(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name   string
		delete func(*outbox.Repository, time.Duration) (int64, error)
		target state
	}{
		{"Processed", func(r *outbox.Repository, d time.Duration) (int64, error) { return r.DeleteProcessedBatch(ctx, d, 100) }, stateProcessed},
		{"DeadLettered", func(r *outbox.Repository, d time.Duration) (int64, error) {
			return r.DeleteDeadLetteredBatch(ctx, d, 100)
		}, stateDeadLettered},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Terminal rows were finalized one minute ago in the seed factory.
			t.Run("past retention deletes only the target state", func(t *testing.T) {
				repo, _, pool := newRepo(t)
				ids := map[state]uuid.UUID{}
				for _, st := range allStates {
					ids[st] = seed(t, pool, st).ID
				}

				n, err := c.delete(repo, 0)
				if err != nil {
					t.Fatal(err)
				}
				if n != 1 {
					t.Errorf("deleted %d rows, want 1", n)
				}
				for st, id := range ids {
					if got, want := rowExists(t, pool, id), st != c.target; got != want {
						t.Errorf("%s exists = %v, want %v", st, got, want)
					}
				}
			})

			t.Run("within retention keeps everything", func(t *testing.T) {
				repo, _, pool := newRepo(t)
				id := seed(t, pool, c.target).ID

				n, err := c.delete(repo, time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				if n != 0 || !rowExists(t, pool, id) {
					t.Errorf("deleted %d rows inside retention window", n)
				}
			})
		})
	}
}
