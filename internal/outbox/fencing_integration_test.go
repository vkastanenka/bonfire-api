//go:build integration

package outbox_test

import (
	"context"
	"reflect"
	"testing"

	"bonfire-api/internal/outbox"

	"github.com/google/uuid"
)

// fencedOps are the operations that take a lease and must reject any token that
// is not the row's current (locked_by, attempts) pair.
var fencedOps = map[string]bool{
	"Renew": true, "Release": true, "MarkProcessed": true, "Fail": true, "FailPermanent": true,
}

// TestFencing_ForgedTokenIsRejected: the right row with a wrong owner or a wrong
// attempt number must change nothing.
func TestFencing_ForgedTokenIsRejected(t *testing.T) {
	forgeries := map[string]func(seeded) seeded{
		"wrong worker":       func(s seeded) seeded { s.Worker = uuid.New(); return s },
		"attempt one behind": func(s seeded) seeded { s.Attempt--; return s },
		"attempt one ahead":  func(s seeded) seeded { s.Attempt++; return s },
	}

	for _, op := range matrixOps() {
		if !fencedOps[op.name] {
			continue
		}
		t.Run(op.name, func(t *testing.T) {
			for name, forge := range forgeries {
				for _, st := range []state{stateLeasedLive, stateLeasedExpired} {
					t.Run(name+"/"+st.String(), func(t *testing.T) {
						repo, _, pool := newRepo(t)
						s := seed(t, pool, st)
						before := getRow(t, pool, s.ID)

						if op.run(t, repo, forge(s)) {
							t.Fatal("forged token was accepted")
						}
						if after := getRow(t, pool, s.ID); !reflect.DeepEqual(before, after) {
							t.Fatalf("row changed:\nbefore %+v\nafter  %+v", before, after)
						}
					})
				}
			}
		})
	}
}

// TestFencing_ReclaimedLeaseFencesPreviousOwner: after another worker reclaims the
// event, the original holder's token is dead for every operation, and the new
// owner's token still works.
func TestFencing_ReclaimedLeaseFencesPreviousOwner(t *testing.T) {
	ctx := context.Background()

	for _, op := range matrixOps() {
		if !fencedOps[op.name] {
			continue
		}
		t.Run(op.name, func(t *testing.T) {
			repo, _, pool := newRepo(t)
			s := seed(t, pool, stateLeasedLive)

			other := uuid.New()
			stealLease(t, pool, s.ID, other)
			before := getRow(t, pool, s.ID)

			if op.run(t, repo, s) {
				t.Fatal("previous owner's token was accepted after reclaim")
			}
			if after := getRow(t, pool, s.ID); !reflect.DeepEqual(before, after) {
				t.Fatalf("row changed:\nbefore %+v\nafter  %+v", before, after)
			}

			newToken := outbox.Lease{EventID: s.ID, WorkerID: other, Attempt: s.Attempt + 1}
			if _, err := repo.MarkProcessed(ctx, newToken); err != nil {
				t.Fatalf("new owner could not finish: %v", err)
			}
		})
	}
}
