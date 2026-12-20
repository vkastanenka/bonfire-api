package outbox

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// noopHandler is a minimal handler used to test registration and startup guards.
func noopHandler(context.Context, []byte) error { return nil }

// TestIsPermanent verifies that permanent error markers and wrapped/joined
// fatal or decode errors are classified as non-retryable.
func TestIsPermanent(t *testing.T) {
	t.Parallel()

	type payload struct {
		ID int `json:"id"`
	}

	// Synthesize a real decode error from BindHandler rather than mocking it.
	decodeErr := BindHandler(func(context.Context, payload) error { return nil })(
		context.Background(), []byte(`{"id":"seven"}`))

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"fatal", ErrFatal, true},
		{"wrapped fatal", fmt.Errorf("charge failed: %w", ErrFatal), true},
		{"invalid payload", ErrInvalidHandlerPayload, true},
		{"decode failure from BindHandler", decodeErr, true},
		{"plain error", errBoom, false},
		{"deadline exceeded", context.DeadlineExceeded, false},
		{"lease lost", ErrLeaseLost, false},
		{"joined with fatal", errors.Join(errBoom, ErrFatal), true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tt.want, isPermanent(tt.err))
		})
	}
}

// TestBackoff_StaysWithinBounds verifies that backoff stays positive and capped
// at maxBackoff across normal attempts and large/overflowing inputs.
func TestBackoff_StaysWithinBounds(t *testing.T) {
	t.Parallel()

	attempts := []int{math.MaxInt32, 1000}
	for a := 1; a <= 100; a++ {
		attempts = append(attempts, a)
	}

	for _, attempt := range attempts {
		// Sample repeatedly because jitter makes each delay non-deterministic.
		for range 20 {
			d := backoff(attempt)
			require.Positive(t, d, "attempt %d", attempt)
			require.LessOrEqual(t, d, maxBackoff, "attempt %d", attempt)
		}
	}
}

// TestTraceAttr verifies that nil or blank trace IDs omit the slog attribute
// key while non-blank values preserve their string representation.
func TestTraceAttr(t *testing.T) {
	t.Parallel()

	empty := ""
	blank := "   "
	trace := "abc"

	for name, in := range map[string]*string{"nil": nil, "empty": &empty, "blank": &blank} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			require.Empty(t, traceAttr(in).Key, "slog omits an attribute with no key")
		})
	}

	got := traceAttr(&trace)
	require.Equal(t, "trace_id", got.Key)
	require.Equal(t, "abc", got.Value.String())
}

// TestEventInfo_RoundTrip verifies storing and extracting EventInfo from a
// context, and returning ok=false when absent.
func TestEventInfo_RoundTrip(t *testing.T) {
	t.Parallel()

	trace := "abc"
	info := EventInfo{ID: uuid.New(), Type: "t", Attempt: 2, TraceID: &trace}

	got, ok := EventInfoFrom(withEventInfo(context.Background(), info))
	require.True(t, ok)
	require.Equal(t, info, got)

	_, ok = EventInfoFrom(context.Background())
	require.False(t, ok)
}

// TestWorker_DrainTimeout_CoversHandlerAndClaim verifies that DrainTimeout
// accounts for both in-flight handler execution and claim finalization.
func TestWorker_DrainTimeout_CoversHandlerAndClaim(t *testing.T) {
	t.Parallel()

	for name, cfg := range map[string]Config{
		"long handler":  {HandlerTimeout: time.Minute, LeaseDuration: 2 * time.Minute},
		"short handler": {HandlerTimeout: time.Second, LeaseDuration: 10 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w, err := NewWorker(nil, cfg)
			require.NoError(t, err)

			d := w.DrainTimeout()
			require.GreaterOrEqual(t, d, cfg.HandlerTimeout+finalizeTimeout, "an in-flight handler")
			require.GreaterOrEqual(t, d, claimTimeout+finalizeTimeout, "an in-flight claim")
		})
	}
}

// TestWorker_RegisterHandler_PanicsOnDuplicateType verifies that registering a
// second handler for the same event type panics.
func TestWorker_RegisterHandler_PanicsOnDuplicateType(t *testing.T) {
	t.Parallel()

	w, err := NewWorker(nil, Config{})
	require.NoError(t, err)

	w.RegisterHandler("a", noopHandler)

	require.Panics(t, func() { w.RegisterHandler("a", noopHandler) })
	require.NotPanics(t, func() { w.RegisterHandler("b", noopHandler) })
}

// TestWorker_RegisterHandler_PanicsAfterStart verifies that handlers cannot be
// registered once a worker is marked started.
func TestWorker_RegisterHandler_PanicsAfterStart(t *testing.T) {
	t.Parallel()

	w, err := NewWorker(nil, Config{})
	require.NoError(t, err)

	w.started.Store(true)

	require.Panics(t, func() { w.RegisterHandler("a", noopHandler) })
}

// TestWorker_Start_PanicsWithoutHandlers verifies that starting a worker with
// no registered handlers panics.
func TestWorker_Start_PanicsWithoutHandlers(t *testing.T) {
	t.Parallel()

	w, err := NewWorker(nil, Config{})
	require.NoError(t, err)

	require.Panics(t, func() { w.Start(context.Background()) })
}

// TestWorker_Start_PanicsOnSecondCall verifies that calling Start on an
// already-started worker panics.
func TestWorker_Start_PanicsOnSecondCall(t *testing.T) {
	t.Parallel()

	w, err := NewWorker(nil, Config{})
	require.NoError(t, err)
	w.RegisterHandler("a", noopHandler)

	w.started.Store(true)

	require.Panics(t, func() { w.Start(context.Background()) })
}

// TestJanitor_Start_PanicsOnSecondCall verifies that calling Start on an
// already-started janitor panics.
func TestJanitor_Start_PanicsOnSecondCall(t *testing.T) {
	t.Parallel()

	j, err := NewJanitor(nil, JanitorConfig{})
	require.NoError(t, err)

	j.started.Store(true)

	require.Panics(t, func() { j.Start(context.Background()) })
}

// TestStop_BeforeStartIsANoop verifies that calling Stop on unstarted Worker
// and Janitor instances is safe and does not panic.
func TestStop_BeforeStartIsANoop(t *testing.T) {
	t.Parallel()

	w, err := NewWorker(nil, Config{})
	require.NoError(t, err)
	j, err := NewJanitor(nil, JanitorConfig{})
	require.NoError(t, err)

	require.NotPanics(t, func() {
		w.Stop(context.Background())
		j.Stop(context.Background())
	})
}
