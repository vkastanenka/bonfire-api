package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

func TestConfig_WithDefaults(t *testing.T) {
	t.Run("zero value gets every default", func(t *testing.T) {
		c := Config{}.withDefaults()
		if c.PollInterval != defaultPollInterval || c.LeaseDuration != defaultLeaseDuration ||
			c.HandlerTimeout != defaultHandlerTimeout || c.Concurrency != defaultConcurrency ||
			c.SweepInterval != defaultSweepInterval || c.minLease != minLeaseDuration || c.backoff == nil {
			t.Fatalf("unexpected defaults: %+v", c)
		}
	})

	t.Run("negative values fall back to defaults", func(t *testing.T) {
		c := Config{PollInterval: -1, LeaseDuration: -1, HandlerTimeout: -1, Concurrency: -1, SweepInterval: -1}.withDefaults()
		if c.PollInterval != defaultPollInterval || c.LeaseDuration != defaultLeaseDuration ||
			c.HandlerTimeout != defaultHandlerTimeout || c.Concurrency != defaultConcurrency ||
			c.SweepInterval != defaultSweepInterval {
			t.Fatalf("unexpected defaults: %+v", c)
		}
	})

	t.Run("explicit values are kept", func(t *testing.T) {
		in := Config{
			PollInterval:   time.Second,
			LeaseDuration:  time.Minute,
			HandlerTimeout: 2 * time.Second,
			Concurrency:    9,
			SweepInterval:  3 * time.Second,
		}
		out := in.withDefaults()

		if out.PollInterval != in.PollInterval ||
			out.LeaseDuration != in.LeaseDuration ||
			out.HandlerTimeout != in.HandlerTimeout ||
			out.Concurrency != in.Concurrency ||
			out.SweepInterval != in.SweepInterval {
			t.Fatalf("got %+v, want %+v", out, in)
		}
	})

	t.Run("lease below the floor is raised", func(t *testing.T) {
		if got := (Config{LeaseDuration: time.Second}).withDefaults().LeaseDuration; got != minLeaseDuration {
			t.Fatalf("lease = %v, want %v", got, minLeaseDuration)
		}
	})

	t.Run("minLease override lets tests use short leases", func(t *testing.T) {
		if got := (Config{LeaseDuration: time.Second, minLease: 100 * time.Millisecond}).withDefaults().LeaseDuration; got != time.Second {
			t.Fatalf("lease = %v, want 1s", got)
		}
	})

	t.Run("custom backoff is preserved and the default follows the schedule", func(t *testing.T) {
		if got := (Config{backoff: func(int) time.Duration { return 7 }}).withDefaults().backoff(1); got != 7 {
			t.Fatalf("custom backoff = %v, want 7", got)
		}
		d := Config{}.withDefaults().backoff(1)
		if d < baseBackoff/2 || d >= baseBackoff {
			t.Fatalf("default backoff(1) = %v, want [%v, %v)", d, baseBackoff/2, baseBackoff)
		}
	})
}

func TestJanitorConfig_WithDefaults(t *testing.T) {
	c := JanitorConfig{}.withDefaults()
	if c.Interval != defaultJanitorInterval || c.ProcessedRetention != defaultProcessedRetention ||
		c.DeadLetterRetention != defaultDeadLetterRetention || c.BatchSize != defaultJanitorBatchSize {
		t.Fatalf("unexpected defaults: %+v", c)
	}

	neg := JanitorConfig{Interval: -1, ProcessedRetention: -1, DeadLetterRetention: -1, BatchSize: -5}.withDefaults()
	if neg != c {
		t.Fatalf("negative values gave %+v, want the defaults %+v", neg, c)
	}

	in := JanitorConfig{Interval: time.Second, ProcessedRetention: time.Minute, DeadLetterRetention: time.Hour, BatchSize: 7}
	if got := in.withDefaults(); got != in {
		t.Fatalf("explicit values changed: %+v", got)
	}
}

func TestWorker_HeartbeatInterval(t *testing.T) {
	if got := NewWorker(nil, Config{LeaseDuration: 30 * time.Second}).heartbeatInterval(); got != 10*time.Second {
		t.Fatalf("heartbeat = %v, want 10s (a third of the lease)", got)
	}

	// Even at the minimum lease, a renewal attempt must have longer than its own
	// timeout, and several attempts must fit inside one lease.
	w := NewWorker(nil, Config{LeaseDuration: time.Nanosecond})
	hb := w.heartbeatInterval()
	if hb <= renewTimeout {
		t.Fatalf("heartbeat %v is not above renewTimeout %v", hb, renewTimeout)
	}
	if w.cfg.LeaseDuration/hb < 3 {
		t.Fatalf("only %d heartbeats fit in a %v lease", w.cfg.LeaseDuration/hb, w.cfg.LeaseDuration)
	}
}

// These pin today's constants. Update the numbers deliberately if the timeouts change.
func TestWorker_DrainTimeout(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want time.Duration
	}{
		{"default handler timeout: handlers dominate", Config{}, 21 * time.Second},
		{"short handler timeout: an in-flight claim dominates", Config{HandlerTimeout: time.Second}, 10 * time.Second},
	}
	for _, c := range cases {
		if got := NewWorker(nil, c.cfg).DrainTimeout(); got != c.want {
			t.Errorf("%s: DrainTimeout = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestIsPermanent(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"plain error", errors.New("x"), false},
		{"ErrFatal", ErrFatal, true},
		{"wrapped ErrFatal", fmt.Errorf("ctx: %w", ErrFatal), true},
		{"ErrInvalidHandlerPayload", ErrInvalidHandlerPayload, true},
		{"wrapped payload error", fmt.Errorf("%w: %w", ErrInvalidHandlerPayload, errors.New("x")), true},
		{"lease lost is not permanent", ErrLeaseLost, false},
		{"deadline exceeded is retried", context.DeadlineExceeded, false},
	}
	for _, c := range cases {
		if got := isPermanent(c.err); got != c.want {
			t.Errorf("%s: isPermanent = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestWorkerBackoff_Schedule(t *testing.T) {
	cases := []struct {
		attempt int
		capped  time.Duration
	}{
		{1, time.Second}, {2, 2 * time.Second}, {12, 2048 * time.Second}, {13, time.Hour}, {50, time.Hour},
	}
	for _, c := range cases {
		for range 200 {
			if d := backoff(c.attempt); d < c.capped/2 || d >= c.capped {
				t.Fatalf("backoff(%d) = %v, want [%v, %v)", c.attempt, d, c.capped/2, c.capped)
			}
		}
	}
}

func TestTraceAttr(t *testing.T) {
	empty := ""
	for name, in := range map[string]*string{"nil": nil, "empty": &empty} {
		if a := traceAttr(in); !a.Equal(slog.Attr{}) {
			t.Errorf("%s: got %v, want the zero attr", name, a)
		}
	}

	id := "abc"
	if a := traceAttr(&id); a.Key != "trace_id" || a.Value.String() != "abc" {
		t.Errorf("got %v, want trace_id=abc", a)
	}
}

func TestEventInfoContext(t *testing.T) {
	if _, ok := EventInfoFrom(context.Background()); ok {
		t.Fatal("found EventInfo in a bare context")
	}

	trace := "t-1"
	want := EventInfo{ID: uuid.New(), Type: "x", Attempt: 3, TraceID: &trace}
	got, ok := EventInfoFrom(withEventInfo(context.Background(), want))
	if !ok || got.ID != want.ID || got.Type != want.Type || got.Attempt != want.Attempt || got.TraceID != want.TraceID {
		t.Fatalf("round trip gave %+v (ok=%v), want %+v", got, ok, want)
	}
}

func TestHasUnstorableEscape(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"empty", ``, false},
		{"single byte", `{`, false},
		{"no escapes", `{"s":"hello"}`, false},
		{"nul", `{"s":"\u0000"}`, true},
		{"nul in the middle", `{"s":"a\u0000b"}`, true},
		{"nul in a key", `{"\u0000":1}`, true},
		{"escaped backslash before u0000 text", `{"s":"\\u0000"}`, false},
		{"escaped backslash then a real nul", `{"s":"\\\u0000"}`, true},
		{"other escapes", `{"s":"\n\t\"\/\b\f\r"}`, false},
		{"ordinary unicode escapes", `{"s":"\u00e9\u4e2d"}`, false},
		{"uppercase hex", `{"s":"\u00E9"}`, false},
		{"valid surrogate pair", `{"s":"\ud83d\ude00"}`, false},
		{"valid pair, uppercase", `{"s":"\uD83D\uDE00"}`, false},
		{"highest pair", `{"s":"\udbff\udfff"}`, false},
		{"just below the surrogate range", `{"s":"\ud7ff"}`, false},
		{"just above the surrogate range", `{"s":"\ue000"}`, false},
		{"two pairs in a row", `{"s":"\ud83d\ude00\ud83d\ude01"}`, false},
		{"lone high surrogate", `{"s":"\ud800"}`, true},
		{"lone low surrogate", `{"s":"\udc00"}`, true},
		{"reversed pair", `{"s":"\ude00\ud83d"}`, true},
		{"high surrogate then an ordinary escape", `{"s":"\ud83d\u0041"}`, true},
		{"high surrogate then a plain character", `{"s":"\ud83dA"}`, true},
		{"valid pair then a lone low surrogate", `{"s":"\ud83d\ude00\ude00"}`, true},
		{"valid pair then nul", `{"s":"\ud83d\ude00\u0000"}`, true},
	}
	for _, c := range cases {
		if got := hasUnstorableEscape([]byte(c.in)); got != c.want {
			t.Errorf("%s: hasUnstorableEscape(%s) = %v, want %v", c.name, c.in, got, c.want)
		}
	}
}

// Ground truth for strings: json.Marshal of a Go string only produces a
// jsonb-hostile escape for NUL. Invalid UTF-8 becomes \ufffd, and control
// characters, U+2028/2029 and <>& become ordinary non-surrogate escapes.
func FuzzHasUnstorableEscape_MarshalGroundTruth(f *testing.F) {
	for _, s := range []string{"", "plain", "nul\x00byte", "\xff\xfe", "\u2028\u2029", "<>&", "\U0001F600", "\\u0000", "\x01\x1f"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		b, err := json.Marshal(s)
		if err != nil {
			t.Skip()
		}
		if got, want := hasUnstorableEscape(b), strings.ContainsRune(s, 0); got != want {
			t.Fatalf("hasUnstorableEscape(%s) = %v, want %v for %q", b, got, want, s)
		}
	})
}

func FuzzHasUnstorableEscape_ArbitraryBytes(f *testing.F) {
	f.Add([]byte(`{"s":"\ud800"}`))
	f.Add([]byte(`\`))
	f.Add([]byte(`\u`))
	f.Add([]byte(`\ud83d\`))
	f.Fuzz(func(t *testing.T, b []byte) {
		got := hasUnstorableEscape(b) // must never panic
		if got && !bytes.Contains(b, []byte(`\u`)) {
			t.Fatalf("reported an unicode escape in %q, which has none", b)
		}
	})
}

func TestFormatLastError(t *testing.T) {
	if formatLastError(nil) != nil {
		t.Fatal("nil error must give nil")
	}

	cases := []struct{ name, in, want string }{
		{"plain", "boom", "boom"},
		{"empty", "", "unknown error"},
		{"blank", "   \t\n", "unknown error"},
		{"nbsp only", "\u00a0\u2003", "unknown error"},
		{"nul only", "\x00\x00", "unknown error"},
		{"nul inside", "a\x00b", "ab"},
		{"invalid utf8", "bad\xffbyte", "bad\uFFFDbyte"},
	}
	for _, c := range cases {
		if got := *formatLastError(errors.New(c.in)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}

	t.Run("limit boundary", func(t *testing.T) {
		exact := strings.Repeat("é", maxLastErrorLen)
		if got := *formatLastError(errors.New(exact)); got != exact {
			t.Error("a message of exactly the limit must be unchanged")
		}

		got := *formatLastError(errors.New(strings.Repeat("é", maxLastErrorLen+1)))
		if n := utf8.RuneCountInString(got); n != maxLastErrorLen {
			t.Errorf("truncated to %d runes, want %d", n, maxLastErrorLen)
		}
		if want := strings.Repeat("é", maxLastErrorLen-3) + "..."; got != want {
			t.Error("truncation must keep whole runes and end with an ellipsis")
		}
	})
}

// Whatever a handler returns, the result must satisfy the last_error constraint.
func FuzzFormatLastError(f *testing.F) {
	for _, s := range []string{"boom", "", "   ", "nul\x00byte", "bad\xff", strings.Repeat("é", 5000), "\u00a0\u2003"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, msg string) {
		p := formatLastError(errors.New(msg))
		if p == nil {
			t.Fatal("nil result for a non-nil error")
		}
		s := *p
		switch {
		case !utf8.ValidString(s):
			t.Fatalf("invalid UTF-8: %q", s)
		case strings.ContainsRune(s, 0):
			t.Fatalf("contains NUL: %q", s)
		case strings.TrimSpace(s) == "":
			t.Fatalf("blank: %q", s)
		case utf8.RuneCountInString(s) > maxLastErrorLen:
			t.Fatalf("%d runes, over the limit", utf8.RuneCountInString(s))
		}

		// Messages that were already storable must pass through untouched.
		if utf8.ValidString(msg) && !strings.ContainsRune(msg, 0) && strings.TrimSpace(msg) != "" &&
			utf8.RuneCountInString(msg) <= maxLastErrorLen && s != msg {
			t.Fatalf("a storable message was altered: %q -> %q", msg, s)
		}
	})
}
