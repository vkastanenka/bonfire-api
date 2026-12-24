package errs

import (
	"errors"
	"fmt"
	"maps"
	"strconv"
	"sync"
	"testing"
	"time"
)

// TestConcurrentUse exercises a shared sentinel and Formatter across concurrent
// goroutines under `go test -race`, verifying immutability, copy isolation,
// formatting, and sentinel identity without cross-goroutine state leaks.
func TestConcurrentUse(t *testing.T) {
	sentinel := NotFound("USER_MISSING", "no such user", Config{
		Metadata:   map[string]string{"shared": "v"},
		Details:    []Detail{NewBadRequest(NewFieldViolation("name", "required", ""))},
		RetryDelay: time.Second,
	})
	f := mustFormatter(t, "api.example.com")

	const goroutines = 32
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()

			derived := sentinel.
				WithMetadata(map[string]string{"worker": id}).
				WithDetails(NewHelp(NewHelpLink("docs", "https://example.com"))).
				WithCause(fmt.Errorf("cause %s", id))

			// Ensure mutating returned metadata maps does not affect derived or sentinel state.
			if m := derived.Metadata(); m != nil {
				m["scratch"] = "x"
			}
			// Ensure mutating sentinel metadata copy does not affect shared state.
			if m := sentinel.Metadata(); m != nil {
				m["scratch"] = "x"
			}
			_ = derived.Details()

			// Exercise formatting, string formatting, and structured logging concurrently.
			s := f.Format(derived, id)
			_ = derived.Error()
			_ = derived.LogValue()

			// Ensure derived metadata keeps this worker's own entry.
			if got := derived.Metadata()["worker"]; got != id {
				t.Errorf("worker %s: metadata worker = %q", id, got)
			}
			// Ensure formatted status keeps a valid detail URL from expected details.
			if got := s.Details[len(s.Details)-1].TypeURL(); got != DetailHelp && got != DetailBadRequest {
				t.Errorf("worker %s: unexpected last detail %s", id, got)
			}
			// Ensure derived error still matches its sentinel.
			if !errors.Is(derived, sentinel) {
				t.Errorf("worker %s: derived error lost identity", id)
			}
		}(strconv.Itoa(i))
	}
	wg.Wait()

	// Ensure sentinel metadata remains unchanged after concurrent derivation.
	if want := map[string]string{"shared": "v"}; !maps.Equal(sentinel.Metadata(), want) {
		t.Errorf("sentinel metadata = %v, want %v", sentinel.Metadata(), want)
	}
	// Ensure sentinel details slice remains unchanged.
	if got := len(sentinel.Details()); got != 1 {
		t.Errorf("sentinel details = %d, want 1", got)
	}
	// Ensure sentinel cause and retry delay remain unchanged.
	if sentinel.Unwrap() != nil || sentinel.RetryDelay() != time.Second {
		t.Error("sentinel cause or retry delay changed")
	}
}
