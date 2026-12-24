package util

import (
	"context"
	"math"
	"testing"
	"time"
)

// expectedBackoffCap is the documented schedule: base doubled per attempt
// (Backoff stops doubling after 30 shifts), limited to maxDelay when set.
func expectedBackoffCap(attempt int, base, maxDelay time.Duration) time.Duration {
	c := base
	for i := 1; i < attempt && i <= 30; i++ {
		if maxDelay > 0 && c >= maxDelay {
			break
		}
		if c > math.MaxInt64/2 {
			c = math.MaxInt64
			break
		}
		c *= 2
	}
	if maxDelay > 0 && c > maxDelay {
		c = maxDelay
	}
	return c
}

func inHalfJitterRange(t *testing.T, d, capped time.Duration, label string) {
	t.Helper()
	if d < capped/2 || d >= capped {
		t.Fatalf("%s: %v is outside [%v, %v)", label, d, capped/2, capped)
	}
}

func TestBackoff_ExplicitSchedule(t *testing.T) {
	cases := []struct {
		attempt int
		capped  time.Duration
	}{
		{1, time.Second}, {2, 2 * time.Second}, {3, 4 * time.Second},
		{12, 2048 * time.Second}, {13, time.Hour}, {14, time.Hour}, {100, time.Hour},
		{0, time.Second}, {-7, time.Second}, // attempts below 1 clamp to 1
	}
	for _, c := range cases {
		for range 200 {
			inHalfJitterRange(t, Backoff(c.attempt, time.Second, time.Hour), c.capped, "attempt")
		}
	}
}

func TestBackoff_MatchesScheduleForEveryAttempt(t *testing.T) {
	for attempt := -3; attempt <= 60; attempt++ {
		want := expectedBackoffCap(attempt, time.Second, time.Hour)
		for range 100 {
			inHalfJitterRange(t, Backoff(attempt, time.Second, time.Hour), want, "schedule")
		}
	}
}

func TestBackoff_NonPositiveBaseIsZero(t *testing.T) {
	for _, base := range []time.Duration{0, -1, -time.Hour} {
		if d := Backoff(5, base, time.Hour); d != 0 {
			t.Errorf("Backoff(base=%v) = %v, want 0", base, d)
		}
	}
}

func TestBackoff_NoCapDoesNotOverflow(t *testing.T) {
	want := time.Second << 30 // the shift limit
	for range 200 {
		inHalfJitterRange(t, Backoff(1_000_000, time.Second, 0), want, "uncapped")
	}
}

// Once doubling would overflow int64, the delay must saturate at the cap. It
// must never fall back to a small value.
//
// Predicted to FAIL today: on overflow Backoff falls back to base, so with a
// 1h base the delay drops from 24h back to about 1h at attempt 23. Production
// uses a 1s base, where overflow is unreachable, so this is latent. The fix is
// in the notes after the code: use math.MaxInt64 instead of base on overflow.
func TestBackoff_SaturatesInsteadOfWrappingToBase(t *testing.T) {
	for attempt := 20; attempt <= 60; attempt++ {
		for range 50 {
			d := Backoff(attempt, time.Hour, 24*time.Hour)
			if d < 12*time.Hour || d >= 24*time.Hour {
				t.Fatalf("attempt %d: %v, want within [12h, 24h)", attempt, d)
			}
		}
	}
}

func FuzzBackoff(f *testing.F) {
	f.Add(1, int64(time.Second), int64(time.Hour))
	f.Add(0, int64(0), int64(0))
	f.Add(1_000_000, int64(math.MaxInt64), int64(0))
	f.Add(-5, int64(1), int64(-1))
	f.Add(31, int64(time.Hour), int64(24*time.Hour))

	f.Fuzz(func(t *testing.T, attempt int, base, maxDelay int64) {
		d := Backoff(attempt, time.Duration(base), time.Duration(maxDelay))
		switch {
		case d < 0:
			t.Fatalf("negative delay %v", d)
		case base <= 0 && d != 0:
			t.Fatalf("non-positive base gave %v", d)
		case base > 0 && maxDelay > 0 && d > time.Duration(maxDelay):
			t.Fatalf("delay %v exceeds the cap %v", d, time.Duration(maxDelay))
		}
	})
}

func TestJitter_Bounds(t *testing.T) {
	zeros := []struct{ max, interval time.Duration }{{0, time.Hour}, {time.Hour, 0}, {-1, time.Hour}, {time.Hour, -1}}
	for _, z := range zeros {
		if d := Jitter(z.max, z.interval); d != 0 {
			t.Errorf("Jitter(%v, %v) = %v, want 0", z.max, z.interval, d)
		}
	}

	for _, c := range []struct{ max, interval, limit time.Duration }{
		{10 * time.Millisecond, time.Hour, 10 * time.Millisecond},
		{time.Hour, 10 * time.Millisecond, 10 * time.Millisecond},
	} {
		for range 1000 {
			if d := Jitter(c.max, c.interval); d < 0 || d >= c.limit {
				t.Fatalf("Jitter(%v, %v) = %v, want [0, %v)", c.max, c.interval, d, c.limit)
			}
		}
	}
}

func TestSleepCtx(t *testing.T) {
	t.Run("full duration elapses", func(t *testing.T) {
		if !SleepCtx(context.Background(), 10*time.Millisecond) {
			t.Fatal("want true")
		}
	})
	t.Run("non-positive duration on a live context", func(t *testing.T) {
		if !SleepCtx(context.Background(), 0) || !SleepCtx(context.Background(), -time.Second) {
			t.Fatal("want true")
		}
	})
	t.Run("non-positive duration on a cancelled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if SleepCtx(ctx, 0) {
			t.Fatal("want false")
		}
	})
	t.Run("cancellation interrupts a long sleep", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		go func() { time.Sleep(20 * time.Millisecond); cancel() }()

		start := time.Now()
		if SleepCtx(ctx, time.Hour) {
			t.Fatal("want false")
		}
		if time.Since(start) > 2*time.Second {
			t.Fatal("did not return promptly after cancellation")
		}
	})
}
