package outbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"bonfire-api/internal/outbox"

	"github.com/google/uuid"
)

func i32(v int32) *int32 { return &v }

func hasCode(err error, code string) bool {
	return err != nil && strings.Contains(err.Error(), code)
}

func TestNew_Validation(t *testing.T) {
	ok := map[string]int{"i": 1}
	type nulPayload struct{ S string }

	cases := []struct {
		name      string
		eventType string
		traceID   string
		payload   any
		opts      []outbox.NewOptions
		wantCode  string
	}{
		{"type blank", "   ", "", ok, nil, "OUTBOX_EVENT_TYPE_INVALID"},
		{"type empty", "", "", ok, nil, "OUTBOX_EVENT_TYPE_INVALID"},
		{"type with NUL", "a\x00b", "", ok, nil, "OUTBOX_EVENT_TYPE_INVALID"},
		{"type invalid UTF-8", "a\xffb", "", ok, nil, "OUTBOX_EVENT_TYPE_INVALID"},
		{"type 101 runes", strings.Repeat("é", 101), "", ok, nil, "OUTBOX_EVENT_TYPE_INVALID"},
		{"trace id 129 runes", "t", strings.Repeat("é", 129), ok, nil, "OUTBOX_EVENT_TRACE_ID_TOO_LONG"},
		{"max attempts zero", "t", "", ok, []outbox.NewOptions{{MaxAttempts: i32(0)}}, "OUTBOX_EVENT_MAX_ATTEMPTS_INVALID"},
		{"max attempts negative", "t", "", ok, []outbox.NewOptions{{MaxAttempts: i32(-3)}}, "OUTBOX_EVENT_MAX_ATTEMPTS_INVALID"},
		{"unmarshalable payload", "t", "", make(chan int), nil, "OUTBOX_EVENT_JSON_MARSHAL_FAILED"},
		{"empty object", "t", "", map[string]string{}, nil, "OUTBOX_EVENT_PAYLOAD_EMPTY"},
		{"empty array", "t", "", []int{}, nil, "OUTBOX_EVENT_PAYLOAD_EMPTY"},
		{"json null", "t", "", nil, nil, "OUTBOX_EVENT_PAYLOAD_EMPTY"},
		{"nul character in payload", "t", "", nulPayload{S: "a\x00b"}, nil, "OUTBOX_EVENT_PAYLOAD_INVALID_CHAR"},
		{"payload one byte over the limit", "t", "", strings.Repeat("x", 65535), nil, "OUTBOX_EVENT_PAYLOAD_TOO_LARGE"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ev, err := outbox.New(c.eventType, c.traceID, c.payload, c.opts...)
			if err == nil {
				t.Fatalf("New succeeded (%+v), want %s", ev, c.wantCode)
			}
			if !hasCode(err, c.wantCode) {
				t.Fatalf("error = %v, want code %s", err, c.wantCode)
			}
		})
	}
}

func TestNew_ValidEvents(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		ev, err := outbox.New("user.created", "trace-1", map[string]int{"i": 1})
		if err != nil {
			t.Fatal(err)
		}
		if ev.Type != "user.created" || ev.MaxAttempts != 20 { // 20 is the documented default
			t.Errorf("got type %q max_attempts %d", ev.Type, ev.MaxAttempts)
		}
		if ev.TraceID == nil || *ev.TraceID != "trace-1" {
			t.Errorf("trace id = %v", ev.TraceID)
		}
		if ev.ID.Version() != 7 {
			t.Errorf("id version = %d, want 7", ev.ID.Version())
		}
		if string(ev.Payload) != `{"i":1}` {
			t.Errorf("payload = %s", ev.Payload)
		}
		if ev.Attempts != 0 || ev.LockedBy != nil || ev.ProcessedAt != nil {
			t.Errorf("a new event must be pending: %+v", ev)
		}
	})

	t.Run("custom max attempts", func(t *testing.T) {
		ev, err := outbox.New("t", "", map[string]int{"i": 1}, outbox.NewOptions{MaxAttempts: i32(5)})
		if err != nil || ev.MaxAttempts != 5 {
			t.Fatalf("got (%+v, %v), want max_attempts 5", ev, err)
		}
	})

	t.Run("unstorable trace ids are dropped, not rejected", func(t *testing.T) {
		for _, tr := range []string{"", "   ", "a\x00b", "bad\xff"} {
			ev, err := outbox.New("t", tr, map[string]int{"i": 1})
			if err != nil || ev.TraceID != nil {
				t.Errorf("trace %q: got (%v, %v), want a nil trace id and no error", tr, ev, err)
			}
		}
	})

	t.Run("limits are inclusive", func(t *testing.T) {
		boundary := []struct {
			name, typ, trace string
			payload          any
		}{
			{"type at 100 runes", strings.Repeat("é", 100), "", map[string]int{"i": 1}},
			{"trace id at 128 runes", "t", strings.Repeat("é", 128), map[string]int{"i": 1}},
			{"payload exactly at the limit", "t", "", strings.Repeat("x", 65534)}, // 65534 + 2 quotes = 64 KiB
		}
		for _, b := range boundary {
			if _, err := outbox.New(b.typ, b.trace, b.payload); err != nil {
				t.Errorf("%s: %v", b.name, err)
			}
		}
	})

	t.Run("ids are unique", func(t *testing.T) {
		seen := map[uuid.UUID]bool{}
		for range 1000 {
			ev, err := outbox.New("t", "", map[string]int{"i": 1})
			if err != nil {
				t.Fatal(err)
			}
			if seen[ev.ID] {
				t.Fatalf("duplicate id %s", ev.ID)
			}
			seen[ev.ID] = true
		}
	})
}

type shape struct {
	N int    `json:"n"`
	S string `json:"s"`
}

type ctxKey struct{}

func TestBindHandler(t *testing.T) {
	t.Run("decodes the payload and passes the context through", func(t *testing.T) {
		var got shape
		var gotCtx context.Context
		h := outbox.BindHandler[shape](func(ctx context.Context, p shape) error {
			got, gotCtx = p, ctx
			return nil
		})

		ctx := context.WithValue(context.Background(), ctxKey{}, "v")
		if err := h(ctx, []byte(`{"n":3,"s":"x","extra":true}`)); err != nil { // unknown fields are ignored
			t.Fatal(err)
		}
		if got != (shape{N: 3, S: "x"}) {
			t.Errorf("payload = %+v", got)
		}
		if gotCtx.Value(ctxKey{}) != "v" {
			t.Error("context was not passed through")
		}
	})

	t.Run("undecodable payloads are permanent and skip the handler", func(t *testing.T) {
		for name, raw := range map[string]string{
			"truncated":     `{`,
			"wrong type":    `{"n":"x"}`,
			"empty":         ``,
			"not an object": `[1,2]`,
		} {
			h := outbox.BindHandler[shape](func(context.Context, shape) error {
				t.Errorf("%s: handler ran for an undecodable payload", name)
				return nil
			})
			if err := h(context.Background(), []byte(raw)); !errors.Is(err, outbox.ErrInvalidHandlerPayload) {
				t.Errorf("%s: error = %v, want ErrInvalidHandlerPayload", name, err)
			}
		}
	})

	t.Run("the underlying decode error stays reachable", func(t *testing.T) {
		h := outbox.BindHandler[shape](func(context.Context, shape) error { return nil })
		var syn *json.SyntaxError
		if err := h(context.Background(), []byte(`{`)); !errors.As(err, &syn) {
			t.Errorf("error = %v, want it to wrap *json.SyntaxError", err)
		}
	})

	t.Run("json null decodes to the zero value", func(t *testing.T) {
		called := false
		h := outbox.BindHandler[shape](func(_ context.Context, p shape) error {
			called = true
			if p != (shape{}) {
				t.Errorf("payload = %+v, want the zero value", p)
			}
			return nil
		})
		if err := h(context.Background(), []byte(`null`)); err != nil || !called {
			t.Fatalf("got (called=%v, err=%v)", called, err)
		}
	})

	t.Run("handler errors pass through unchanged", func(t *testing.T) {
		sentinel := errors.New("handler failed")
		h := outbox.BindHandler[shape](func(context.Context, shape) error { return sentinel })

		err := h(context.Background(), []byte(`{"n":1}`))
		if !errors.Is(err, sentinel) || errors.Is(err, outbox.ErrInvalidHandlerPayload) {
			t.Fatalf("error = %v, want the handler's own error, not a payload error", err)
		}
	})
}
