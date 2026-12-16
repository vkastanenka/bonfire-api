//go:build integration

package outbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"bonfire-api/internal/outbox"
)

type fuzzPayload struct {
	S string `json:"s"`
	N int    `json:"n"`
}

// FuzzNew_AcceptedEventsAreStorable checks the one-way contract between the
// constructor and the table: anything New accepts, the database must accept.
// (The reverse need not hold; New is allowed to be stricter.)
func FuzzNew_AcceptedEventsAreStorable(f *testing.F) {
	repo, _, _ := newRepo(f)
	ctx := context.Background()

	f.Add("user.created", "trace-1", "hello", int32(3))
	f.Add("t", "", "", int32(1))
	f.Add(" x ", "\x00", "\u0000", int32(5))
	f.Add("ünï", strings.Repeat("a", 128), "\xff\xfe", int32(0))
	f.Add(strings.Repeat("x", 100), strings.Repeat("é", 129), "\\u0000", int32(2))
	f.Add("t", "\u00a0", "\u2003\u200b", int32(2147483647))

	f.Fuzz(func(t *testing.T, eventType, traceID, s string, maxAttempts int32) {
		ev, err := outbox.New(eventType, traceID, fuzzPayload{S: s, N: 1},
			outbox.NewOptions{MaxAttempts: &maxAttempts})
		if err != nil {
			return // rejected up front; nothing to check
		}
		if err := repo.Create(ctx, ev); err != nil {
			t.Fatalf("New accepted but the database rejected: %v\n type=%q trace=%q s=%q max=%d",
				err, eventType, traceID, s, maxAttempts)
		}
	})
}

// FuzzFail_LastErrorAlwaysStorable checks that whatever a handler returns, the
// failure can be recorded. A rejected write here would strand the event until its
// lease lapses.
func FuzzFail_LastErrorAlwaysStorable(f *testing.F) {
	repo, _, pool := newRepo(f)
	ctx := context.Background()

	f.Add("boom")
	f.Add("")
	f.Add("   ")
	f.Add("nul\x00byte")
	f.Add("bad utf8 \xff\xfe")
	f.Add(strings.Repeat("é", 5000))
	f.Add("\u00a0\u2003")

	f.Fuzz(func(t *testing.T, msg string) {
		s := seed(t, pool, stateLeasedLive)
		_, err := repo.Fail(ctx, s.lease(), outbox.Failure{Err: errors.New(msg), RetryDelay: time.Second})
		if err != nil {
			t.Fatalf("Fail rejected message %q: %v", msg, err)
		}
	})
}

// TestNew_RawJSONEdgeCases feeds hand-written JSON through the constructor. For
// anything New accepts, the database must accept too.
func TestNew_RawJSONEdgeCases(t *testing.T) {
	repo, _, _ := newRepo(t)
	ctx := context.Background()

	cases := []struct {
		name       string
		raw        string
		mustReject bool
	}{
		{"nul escape", `{"s":"\u0000"}`, true},
		{"nul escape after text", `{"s":"a\u0000b"}`, true},
		{"json null", `null`, true},
		{"empty object", `{}`, true},
		{"escaped backslash then u0000 text", `{"s":"\\u0000"}`, false},
		{"valid surrogate pair", `{"s":"\ud83d\ude00"}`, false},
		{"lone high surrogate", `{"s":"\ud800"}`, true},
		{"lone low surrogate", `{"s":"\udc00"}`, true},
		{"low then high (reversed pair)", `{"s":"\ude00\ud83d"}`, true},
		{"high surrogate then non-surrogate escape", `{"s":"\ud83d\u0041"}`, true},
		{"huge exponent", `{"n":1e400}`, false},
		{"negative zero", `{"n":-0}`, false},
		{"duplicate keys", `{"k":1,"k":2}`, false},
		{"top-level scalar", `"just a string"`, false},
		{"top-level number", `42`, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ev, err := outbox.New(testType, "", json.RawMessage(c.raw))
			if err != nil {
				if !c.mustReject {
					t.Logf("New rejected %s: %v", c.raw, err)
				}
				return
			}
			if c.mustReject {
				t.Fatalf("New accepted %s, want rejection", c.raw)
			}
			if err := repo.Create(ctx, ev); err != nil {
				t.Fatalf("New accepted %s but the database rejected it: %v", c.raw, err)
			}
		})
	}
}

// New caps payloads at 64 KiB while the table allows ~100 KB of jsonb text.
// jsonb re-renders with spaces after ':' and ',', so the margin has to cover that
// growth. These cases sit exactly at New's limit.
func TestNew_PayloadLimitAgainstDBLimit(t *testing.T) {
	repo, _, _ := newRepo(t)
	ctx := context.Background()

	t.Run("string payload at the limit", func(t *testing.T) {
		// {"s":"<n x's>"} is n+8 bytes, so n=65528 is exactly 64 KiB.
		ev, err := outbox.New(testType, "", fuzzPayload{S: strings.Repeat("x", 65528-len(`,"n":1`)+0), N: 1})
		if err != nil {
			t.Fatalf("New rejected a payload at the limit: %v", err)
		}
		if len(ev.Payload) > 64*1024 {
			t.Fatalf("payload is %d bytes, test arithmetic is off", len(ev.Payload))
		}
		if err := repo.Create(ctx, ev); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("one byte over is rejected", func(t *testing.T) {
		_, err := outbox.New(testType, "", fuzzPayload{S: strings.Repeat("x", 64*1024), N: 1})
		if err == nil {
			t.Fatal("New accepted an oversized payload")
		}
	})

	t.Run("worst-case jsonb growth stays under the DB limit", func(t *testing.T) {
		// [1,1,...] is 2n+1 bytes but jsonb renders it as [1, 1, ...] (3n).
		// 32767 elements is 65535 bytes and renders to ~98 KB, under 102400.
		ones := make([]int, 32767)
		for i := range ones {
			ones[i] = 1
		}
		ev, err := outbox.New(testType, "", ones)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := repo.Create(ctx, ev); err != nil {
			t.Fatalf("worst-case growth payload rejected by the database: %v", err)
		}
	})
}
