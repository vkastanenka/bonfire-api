package outbox

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestConfig_ZeroValueTakesDefaults verifies that applying defaults to a zero
// Config populates all durations, concurrency limits, and backoff behavior.
func TestConfig_ZeroValueTakesDefaults(t *testing.T) {
	t.Parallel()

	cfg, err := Config{}.withDefaults()

	require.NoError(t, err)
	require.Equal(t, defaultPollInterval, cfg.PollInterval)
	require.Equal(t, defaultLeaseDuration, cfg.LeaseDuration)
	require.Equal(t, defaultHandlerTimeout, cfg.HandlerTimeout)
	require.Equal(t, defaultConcurrency, cfg.Concurrency)
	require.Equal(t, defaultSweepInterval, cfg.SweepInterval)
	require.NotNil(t, cfg.backoff)
}

// TestConfig_ExplicitValuesAreKept verifies that explicitly configured worker
// settings and custom backoff functions are preserved by withDefaults.
func TestConfig_ExplicitValuesAreKept(t *testing.T) {
	t.Parallel()

	in := Config{
		PollInterval:   time.Second,
		LeaseDuration:  time.Minute,
		HandlerTimeout: 2 * time.Second,
		Concurrency:    3,
		SweepInterval:  4 * time.Second,
		backoff:        func(int) time.Duration { return 42 * time.Millisecond },
	}

	out, err := in.withDefaults()

	require.NoError(t, err)
	require.Equal(t, in.PollInterval, out.PollInterval)
	require.Equal(t, in.LeaseDuration, out.LeaseDuration)
	require.Equal(t, in.HandlerTimeout, out.HandlerTimeout)
	require.Equal(t, in.Concurrency, out.Concurrency)
	require.Equal(t, in.SweepInterval, out.SweepInterval)
	require.Equal(t, 42*time.Millisecond, out.backoff(1))
}

// TestConfig_RejectsNegativeValues verifies that negative intervals, timeouts,
// or concurrency values fail validation with ErrConfigInvalid.
func TestConfig_RejectsNegativeValues(t *testing.T) {
	t.Parallel()

	tests := map[string]Config{
		"poll interval":   {PollInterval: -1},
		"lease duration":  {LeaseDuration: -1},
		"handler timeout": {HandlerTimeout: -1},
		"sweep interval":  {SweepInterval: -1},
		"concurrency":     {Concurrency: -1},
	}

	for name, cfg := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := cfg.withDefaults()
			require.ErrorIs(t, err, ErrConfigInvalid)
		})
	}
}

// TestConfig_ConcurrencyRange verifies valid boundary values for Concurrency
// and rejects values above maxBatchSize.
func TestConfig_ConcurrencyRange(t *testing.T) {
	t.Parallel()

	// Confirm both lower and upper valid boundaries pass.
	for _, n := range []int{1, int(maxBatchSize)} {
		_, err := Config{Concurrency: n}.withDefaults()
		require.NoError(t, err, "concurrency %d", n)
	}

	_, err := Config{Concurrency: int(maxBatchSize) + 1}.withDefaults()
	require.ErrorIs(t, err, ErrConfigInvalid)
}

// TestConfig_LeaseMustOutlastHandlerPlusFinalize verifies that LeaseDuration
// must cover HandlerTimeout plus finalizeTimeout so leases do not expire mid-flight.
func TestConfig_LeaseMustOutlastHandlerPlusFinalize(t *testing.T) {
	t.Parallel()

	handler := 10 * time.Second

	t.Run("exactly enough", func(t *testing.T) {
		t.Parallel()

		_, err := Config{HandlerTimeout: handler, LeaseDuration: handler + finalizeTimeout}.withDefaults()
		require.NoError(t, err)
	})

	t.Run("one nanosecond short", func(t *testing.T) {
		t.Parallel()

		_, err := Config{HandlerTimeout: handler, LeaseDuration: handler + finalizeTimeout - 1}.withDefaults()
		require.ErrorIs(t, err, ErrConfigInvalid)
	})

	t.Run("raising only the handler timeout can break the default lease", func(t *testing.T) {
		t.Parallel()

		_, err := Config{HandlerTimeout: defaultLeaseDuration}.withDefaults()
		require.ErrorIs(t, err, ErrConfigInvalid)
	})

	t.Run("lowering only the lease can break the default handler timeout", func(t *testing.T) {
		t.Parallel()

		_, err := Config{LeaseDuration: time.Second}.withDefaults()
		require.ErrorIs(t, err, ErrConfigInvalid)
	})
}

// TestJanitorConfig_ZeroValueTakesDefaults verifies that a zero JanitorConfig
// receives the package's default interval and retention durations.
func TestJanitorConfig_ZeroValueTakesDefaults(t *testing.T) {
	t.Parallel()

	cfg, err := JanitorConfig{}.withDefaults()

	require.NoError(t, err)
	require.Equal(t, defaultJanitorInterval, cfg.Interval)
	require.Equal(t, defaultProcessedRetention, cfg.ProcessedRetention)
	require.Equal(t, defaultDeadLetterRetention, cfg.DeadLetterRetention)
}

// TestJanitorConfig_ExplicitValuesAreKept verifies that non-zero janitor
// settings are preserved unchanged.
func TestJanitorConfig_ExplicitValuesAreKept(t *testing.T) {
	t.Parallel()

	in := JanitorConfig{
		Interval:            time.Second,
		ProcessedRetention:  2 * time.Second,
		DeadLetterRetention: 3 * time.Second,
	}

	out, err := in.withDefaults()

	require.NoError(t, err)
	require.Equal(t, in, out)
}

// TestJanitorConfig_RejectsNegativeValues verifies that negative janitor
// intervals or retention durations fail validation.
func TestJanitorConfig_RejectsNegativeValues(t *testing.T) {
	t.Parallel()

	tests := map[string]JanitorConfig{
		"interval":              {Interval: -1},
		"processed retention":   {ProcessedRetention: -1},
		"dead letter retention": {DeadLetterRetention: -1},
	}

	for name, cfg := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := cfg.withDefaults()
			require.ErrorIs(t, err, ErrConfigInvalid)
		})
	}
}

// TestNewWorkerAndNewJanitor_RejectInvalidConfig verifies that constructors
// propagate ErrConfigInvalid for bad configs and accept zero-value defaults.
func TestNewWorkerAndNewJanitor_RejectInvalidConfig(t *testing.T) {
	t.Parallel()

	// Reject invalid configurations before touching the repository.
	_, err := NewWorker(nil, Config{Concurrency: -1})
	require.ErrorIs(t, err, ErrConfigInvalid)

	_, err = NewJanitor(nil, JanitorConfig{Interval: -1})
	require.ErrorIs(t, err, ErrConfigInvalid)

	// Zero-value configs should construct valid instances with defaults applied.
	w, err := NewWorker(nil, Config{})
	require.NoError(t, err)
	require.NotNil(t, w)

	j, err := NewJanitor(nil, JanitorConfig{})
	require.NoError(t, err)
	require.NotNil(t, j)
}
