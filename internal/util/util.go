package util

import (
	"context"
	"math"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
)

// ToPtr returns a pointer to a copy of v.
func ToPtr[T any](v T) *T {
	return &v
}

// FromPtr returns the value pointed to by v, or the type's zero value if v is nil.
func FromPtr[T any](v *T) T {
	if v == nil {
		var zero T
		return zero
	}
	return *v
}

// DedupeIDs removes duplicate and nil UUIDs from a slice while preserving order.
func DedupeIDs(ids []uuid.UUID) []uuid.UUID {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[uuid.UUID]struct{}, len(ids))
	result := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if id == uuid.Nil {
			continue
		}
		if _, exists := seen[id]; !exists {
			seen[id] = struct{}{}
			result = append(result, id)
		}
	}
	return result
}

// RemoveID filters out all instances of a target UUID from a slice.
func RemoveID(ids []uuid.UUID, target uuid.UUID) []uuid.UUID {
	if len(ids) == 0 {
		return nil
	}
	result := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if id != target {
			result = append(result, id)
		}
	}
	return result
}

// ContainsID reports whether target UUID exists within the provided slice of UUIDs.
func ContainsID(ids []uuid.UUID, target uuid.UUID) bool {
	for _, id := range ids {
		if id == target {
			return true
		}
	}
	return false
}

// UUIDToString converts a uuid.UUID to string, encoding uuid.Nil as an empty string.
func UUIDToString(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

// StringToUUID parses a string into a uuid.UUID, treating empty strings as uuid.Nil.
func StringToUUID(s string) (uuid.UUID, error) {
	if s == "" {
		return uuid.Nil, nil
	}
	return uuid.Parse(s)
}

// ConstantWindow returns a deferrable function that delays execution until the target duration has elapsed.
func ConstantWindow(ctx context.Context, target time.Duration) func() {
	start := time.Now()

	return func() {
		remaining := target - time.Since(start)
		if remaining <= 0 {
			return
		}

		timer := time.NewTimer(remaining)
		defer timer.Stop()

		select {
		case <-timer.C:
		case <-ctx.Done():
		}
	}
}

// Jitter returns a random duration in [0, min(maxJitter, interval)).
func Jitter(maxJitter, interval time.Duration) time.Duration {
	limit := min(maxJitter, interval)
	if limit <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(limit)))
}

// Backoff computes a retry delay using capped exponential backoff starting
// from base, with half-jitter in [capped/2, capped). Attempt is clamped to at
// least 1; if maxDelay is positive, the result is capped at maxDelay.
func Backoff(attempt int, base, maxDelay time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}

	shift := min(max(attempt, 1)-1, 30)
	var capped time.Duration
	if base > math.MaxInt64>>shift {
		capped = math.MaxInt64
	} else {
		capped = base << shift
	}

	if maxDelay > 0 && capped > maxDelay {
		capped = maxDelay
	}

	half := capped / 2
	return half + Jitter(half, half)
}

// SleepCtx waits for d or until ctx is canceled. It reports whether the full
// duration elapsed.
func SleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}

	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
