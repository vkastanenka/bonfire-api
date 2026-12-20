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

func TestIsPermanent(t *testing.T) {
	t.Parallel()

	type payload struct {
		ID int `json:"id"`
	}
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

func TestBackoff_StaysWithinBounds(t *testing.T) {
	t.Parallel()

	attempts := []int{math.MaxInt32, 1000}
	for a := 1; a <= 100; a++ {
		attempts = append(attempts, a)
	}

	for _, attempt := range attempts {
		for range 20 { // the delay is randomized, so sample repeatedly
			d := backoff(attempt)
			require.Positive(t, d, "attempt %d", attempt)
			require.LessOrEqual(t, d, maxBackoff, "attempt %d", attempt)
		}
	}
}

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

// The lifecycle panics below are checked without starting a real worker, which
// would launch goroutines against a nil repository. Where a test needs a
// worker that "has started", it sets the flag directly.

func noopHandler(context.Context, []byte) error { return nil }

func TestWorker_RegisterHandler_PanicsOnDuplicateType(t *testing.T) {
	t.Parallel()
	w, err := NewWorker(nil, Config{})
	require.NoError(t, err)

	w.RegisterHandler("a", noopHandler)

	require.Panics(t, func() { w.RegisterHandler("a", noopHandler) })
	require.NotPanics(t, func() { w.RegisterHandler("b", noopHandler) })
}

func TestWorker_RegisterHandler_PanicsAfterStart(t *testing.T) {
	t.Parallel()
	w, err := NewWorker(nil, Config{})
	require.NoError(t, err)

	w.started.Store(true)

	require.Panics(t, func() { w.RegisterHandler("a", noopHandler) })
}

func TestWorker_Start_PanicsWithoutHandlers(t *testing.T) {
	t.Parallel()
	w, err := NewWorker(nil, Config{})
	require.NoError(t, err)

	require.Panics(t, func() { w.Start(context.Background()) })
}

func TestWorker_Start_PanicsOnSecondCall(t *testing.T) {
	t.Parallel()
	w, err := NewWorker(nil, Config{})
	require.NoError(t, err)
	w.RegisterHandler("a", noopHandler)

	w.started.Store(true)

	require.Panics(t, func() { w.Start(context.Background()) })
}

func TestJanitor_Start_PanicsOnSecondCall(t *testing.T) {
	t.Parallel()
	j, err := NewJanitor(nil, JanitorConfig{})
	require.NoError(t, err)

	j.started.Store(true)

	require.Panics(t, func() { j.Start(context.Background()) })
}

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
