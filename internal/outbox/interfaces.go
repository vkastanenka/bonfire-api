package outbox

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// eventStore is the persistence surface the Worker uses. *Repository satisfies
// it; tests wrap the repository to inject database faults (failed renewals,
// lost result writes) that cannot be triggered deterministically against a
// healthy Postgres.
type eventStore interface {
	ClaimPending(ctx context.Context, workerID uuid.UUID, leaseDuration time.Duration, types []string, limit int32) ([]*Event, error)
	RenewLease(ctx context.Context, l Lease, leaseDuration time.Duration) error
	ReleaseLeaseBatch(ctx context.Context, workerID uuid.UUID, leases []Lease) (int64, error)
	MarkProcessed(ctx context.Context, l Lease) (time.Duration, error)
	Fail(ctx context.Context, l Lease, f Failure) (deadLettered bool, err error)
	DeadLetterExhausted(ctx context.Context, limit int32) ([]ExhaustedEvent, error)
}

var _ eventStore = (*Repository)(nil)
