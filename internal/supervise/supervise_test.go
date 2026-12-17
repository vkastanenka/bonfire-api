package supervise

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func runAsync(ctx context.Context, loop func(context.Context)) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx, "test.loop", loop)
	}()
	return done
}

func waitDone(t *testing.T, done <-chan struct{}, within time.Duration) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(within):
		t.Fatalf("Run did not return within %v", within)
	}
}

func TestRun_ReturnsWhenLoopReturnsNormally(t *testing.T) {
	var calls atomic.Int32
	waitDone(t, runAsync(context.Background(), func(context.Context) { calls.Add(1) }), 5*time.Second)
	if n := calls.Load(); n != 1 {
		t.Fatalf("loop ran %d times, want 1", n)
	}
}

func TestRun_RestartsAfterPanic(t *testing.T) {
	var calls atomic.Int32
	start := time.Now()

	waitDone(t, runAsync(context.Background(), func(context.Context) {
		if calls.Add(1) == 1 {
			panic("boom")
		}
	}), 10*time.Second)

	if n := calls.Load(); n != 2 {
		t.Fatalf("loop ran %d times, want 2", n)
	}
	if elapsed := time.Since(start); elapsed < restartDelay*9/10 {
		t.Fatalf("restarted after %v, want at least ~%v", elapsed, restartDelay)
	}
}

func TestRun_CancelDuringRestartDelayStopsPromptly(t *testing.T) {
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	start := time.Now()
	done := runAsync(ctx, func(context.Context) {
		calls.Add(1)
		panic("always")
	})

	time.Sleep(100 * time.Millisecond) // the loop has panicked and is in its restart delay
	cancel()
	waitDone(t, done, 5*time.Second)

	if elapsed := time.Since(start); elapsed >= restartDelay {
		t.Fatalf("took %v; cancellation should cut the restart delay short", elapsed)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("loop ran %d times, want 1", n)
	}
}

func TestRun_CancelledContextNeverStartsLoop(t *testing.T) {
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	waitDone(t, runAsync(ctx, func(context.Context) { calls.Add(1) }), 5*time.Second)
	if n := calls.Load(); n != 0 {
		t.Fatalf("loop ran %d times on a cancelled context", n)
	}
}

func TestRun_LogsPanicWithAttributes(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	ctx, cancel := context.WithCancel(context.Background())
	// Same goroutine as Run, so the buffer needs no lock.
	Run(ctx, "my.loop", func(context.Context) {
		cancel() // stops the supervisor after this panic, skipping the restart
		panic("kaboom")
	}, "worker_id", "w-1")

	out := buf.String()
	for _, want := range []string{"supervised loop panicked; restarting", "loop=my.loop", "kaboom", "worker_id=w-1"} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q:\n%s", want, out)
		}
	}
}
