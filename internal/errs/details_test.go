package errs

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

// mustMarshal encodes v as JSON and fails the test immediately if marshaling fails.
func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal(%T): %v", v, err)
	}
	return b
}

// toMap marshals v to JSON and decodes it into a generic map so tests can
// check the JSON wire shape rather than the Go struct layout.
func toMap(t *testing.T, v any) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(mustMarshal(t, v), &m); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	return m
}

// assertJSON checks that v marshals to a JSON object matching want.
func assertJSON(t *testing.T, v any, want map[string]any) {
	t.Helper()
	got := toMap(t, v)
	if !reflect.DeepEqual(got, want) {
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(want)
		t.Fatalf("JSON mismatch\n got: %s\nwant: %s", gb, wb)
	}
}

// assertJSONString checks that v marshals to the exact JSON string want.
func assertJSONString(t *testing.T, v any, want string) {
	t.Helper()
	if got := string(mustMarshal(t, v)); got != want {
		t.Fatalf("JSON mismatch\n got: %s\nwant: %s", got, want)
	}
}

// ptr returns a pointer to a copy of v for setting pointer fields in tests.
func ptr[T any](v T) *T { return &v }

func TestDetailTypeURLConstants(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{"ErrorInfo", DetailErrorInfo, "type.googleapis.com/google.rpc.ErrorInfo"},
		{"RetryInfo", DetailRetryInfo, "type.googleapis.com/google.rpc.RetryInfo"},
		{"DebugInfo", DetailDebugInfo, "type.googleapis.com/google.rpc.DebugInfo"},
		{"QuotaFailure", DetailQuotaFailure, "type.googleapis.com/google.rpc.QuotaFailure"},
		{"PreconditionFailure", DetailPreconditionFailure, "type.googleapis.com/google.rpc.PreconditionFailure"},
		{"BadRequest", DetailBadRequest, "type.googleapis.com/google.rpc.BadRequest"},
		{"RequestInfo", DetailRequestInfo, "type.googleapis.com/google.rpc.RequestInfo"},
		{"ResourceInfo", DetailResourceInfo, "type.googleapis.com/google.rpc.ResourceInfo"},
		{"Help", DetailHelp, "type.googleapis.com/google.rpc.Help"},
		{"LocalizedMessage", DetailLocalizedMessage, "type.googleapis.com/google.rpc.LocalizedMessage"},
	}

	seen := make(map[string]string)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Ensure type URL matches expected constant value.
			if tt.got != tt.want {
				t.Errorf("got %q, want %q", tt.got, tt.want)
			}
			// Ensure type URL starts with standard type prefix.
			if !strings.HasPrefix(tt.got, typePrefix) {
				t.Errorf("%q lacks prefix %q", tt.got, typePrefix)
			}
			// Ensure type URL is unique across all detail types.
			if prev, dup := seen[tt.got]; dup {
				t.Errorf("duplicate URL, also used by %s", prev)
			}
			seen[tt.got] = tt.name
		})
	}
}

func TestDetailContract(t *testing.T) {
	tests := []struct {
		name      string
		built     Detail
		wantURL   string
		wantSafe  bool
		wantEmpty bool
	}{
		{
			"ErrorInfo",
			NewErrorInfo(
				"API_DISABLED",
				"googleapis.com",
				map[string]string{
					"consumer": "projects/1",
					"service":  "translate.googleapis.com",
				},
			),
			DetailErrorInfo,
			true,
			false,
		},
		{
			"RetryInfo",
			NewRetryInfo(1500 * time.Millisecond),
			DetailRetryInfo,
			true,
			false,
		},
		{
			"DebugInfo",
			NewDebugInfo("boom", "a.go:1", "b.go:2"),
			DetailDebugInfo,
			false,
			false,
		},
		{
			"QuotaFailure",
			NewQuotaFailure(QuotaViolation{
				Subject:          "project:x",
				Description:      "d",
				APIService:       "svc",
				QuotaMetric:      "m",
				QuotaID:          "id",
				QuotaDimensions:  map[string]string{"region": "us"},
				QuotaValue:       100,
				FutureQuotaValue: ptr(int64(200)),
			}),
			DetailQuotaFailure,
			true,
			true,
		},
		{
			"PreconditionFailure",
			NewPreconditionFailure(NewPreconditionViolation("TOS", "s", "d")),
			DetailPreconditionFailure,
			true,
			true,
		},
		{
			"BadRequest",
			NewBadRequest(
				NewFieldViolation("a", "da", "RA"),
				NewFieldViolation("b", "db", "").WithLocalizedMessage("es", "malo"),
			),
			DetailBadRequest,
			true,
			true,
		},
		{
			"RequestInfo",
			NewRequestInfo("req-1", "serving"),
			DetailRequestInfo,
			true,
			false,
		},
		{
			"ResourceInfo",
			NewResourceInfo("table", "users/1", "alice", "desc"),
			DetailResourceInfo,
			true,
			false,
		},
		{
			"Help",
			NewHelp(NewHelpLink("docs", "https://example.com")),
			DetailHelp,
			true,
			true,
		},
		{
			"LocalizedMessage",
			NewLocalizedMessage("en", "hi"),
			DetailLocalizedMessage,
			true,
			false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			typ := reflect.TypeOf(tt.built)

			// Ensure TypeURL() returns expected type URL.
			if got := tt.built.TypeURL(); got != tt.wantURL {
				t.Errorf("TypeURL() = %q, want %q", got, tt.wantURL)
			}
			// Ensure clientSafe() matches expected client visibility.
			if got := tt.built.clientSafe(); got != tt.wantSafe {
				t.Errorf("clientSafe() = %v, want %v", got, tt.wantSafe)
			}
			// Ensure serialized @type matches expected type URL on the wire.
			if got := toMap(t, tt.built)["@type"]; got != tt.wantURL {
				t.Errorf("constructed @type = %v, want %q", got, tt.wantURL)
			}
			// Ensure constructed detail is not empty.
			if got := tt.built.empty(); got {
				t.Errorf("built.empty() = true, want false")
			}

			// Zero value TypeURL must not depend on the Type field, and
			// clone must stamp it.
			zero := reflect.New(typ).Elem().Interface().(Detail)
			zc := zero.clone()

			// Ensure zero value TypeURL() returns expected type URL.
			if got := zero.TypeURL(); got != tt.wantURL {
				t.Errorf("zero TypeURL() = %q, want %q", got, tt.wantURL)
			}
			// Ensure zero value clone preserves detail type.
			if reflect.TypeOf(zc) != typ {
				t.Errorf("zero clone type = %T, want %v", zc, typ)
			}
			// Ensure cloned zero value preserves @type on the wire.
			if got := toMap(t, zc)["@type"]; got != tt.wantURL {
				t.Errorf("zero clone @type = %v, want %q", got, tt.wantURL)
			}
			// Ensure zero detail empty() matches expected emptiness for type.
			if got := zero.empty(); got != tt.wantEmpty {
				t.Errorf("zero.empty() = %v, want %v", got, tt.wantEmpty)
			}

			// A hand built detail with a bogus Type cannot smuggle it through clone.
			bogus := reflect.New(typ).Elem()
			bogus.FieldByName("Type").SetString("bogus")
			bc := bogus.Interface().(Detail).clone()

			// Ensure clone overwrites bogus Type with expected type URL on the wire.
			if got := toMap(t, bc)["@type"]; got != tt.wantURL {
				t.Errorf("bogus clone @type = %v, want %q", got, tt.wantURL)
			}

			// Constructors already produce normalised values, so clone is a
			// deep equal copy, and cloning is idempotent.
			c1 := tt.built.clone()
			c2 := c1.clone()

			// Ensure clone matches reflected type of original detail.
			if reflect.TypeOf(c1) != typ {
				t.Fatalf("clone type = %T, want %v", c1, typ)
			}
			// Ensure clone is deep equal to original detail.
			if !reflect.DeepEqual(c1, tt.built) {
				t.Errorf("clone differs from original:\n got: %+v\nwant: %+v", c1, tt.built)
			}
			// Ensure cloning a clone is idempotent.
			if !reflect.DeepEqual(c2, c1) {
				t.Errorf("clone is not idempotent:\n got: %+v\nwant: %+v", c2, c1)
			}

			// JSON round trip is lossless.
			out := reflect.New(typ)

			// Ensure marshaled JSON unmarshals without error.
			if err := json.Unmarshal(mustMarshal(t, tt.built), out.Interface()); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			// Ensure round tripped detail matches original value.
			if !reflect.DeepEqual(out.Elem().Interface(), tt.built) {
				t.Errorf("round trip mismatch:\n got: %+v\nwant: %+v", out.Elem().Interface(), tt.built)
			}

			// Value receivers mean *T also implements Detail, so verify clone()
			// returns value type T instead of a pointer that callers could mutate.
			p := reflect.New(typ).Interface().(Detail)

			// Ensure pointer receiver TypeURL() returns expected type URL.
			if got := p.TypeURL(); got != tt.wantURL {
				t.Errorf("pointer TypeURL() = %q, want %q", got, tt.wantURL)
			}
			// Ensure pointer receiver clone() returns value type rather than pointer.
			if got := reflect.TypeOf(p.clone()); got != typ {
				t.Errorf("pointer clone type = %v, want value type %v", got, typ)
			}
		})
	}
}

func TestDetailJSON(t *testing.T) {
	tests := []struct {
		name string
		d    Detail
		want string
	}{
		{
			"ErrorInfo (full)",
			NewErrorInfo("API_DISABLED", "googleapis.com", map[string]string{
				"service": "translate.googleapis.com", "consumer": "projects/455411330361",
			}),
			`{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_DISABLED","domain":"googleapis.com",` +
				`"metadata":{"consumer":"projects/455411330361","service":"translate.googleapis.com"}}`,
		},
		{
			"ErrorInfo (minimal)",
			NewErrorInfo("", "", nil),
			`{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"","domain":""}`,
		},
		{
			"RetryInfo (full)",
			NewRetryInfo(1500 * time.Millisecond),
			`{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"1.5s"}`,
		},
		{
			"RetryInfo (minimal)",
			NewRetryInfo(0),
			`{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"0s"}`,
		},
		{
			"DebugInfo (full)",
			NewDebugInfo("boom", "a.go:1", "b.go:2"),
			`{"@type":"type.googleapis.com/google.rpc.DebugInfo","detail":"boom","stackEntries":["a.go:1","b.go:2"]}`,
		},
		{
			"DebugInfo (minimal)",
			NewDebugInfo(""),
			`{"@type":"type.googleapis.com/google.rpc.DebugInfo","detail":""}`,
		},
		{
			"QuotaFailure (full)",
			NewQuotaFailure(QuotaViolation{
				Subject:          "project:x",
				Description:      "d",
				APIService:       "svc",
				QuotaMetric:      "m",
				QuotaID:          "id",
				QuotaDimensions:  map[string]string{"region": "us"},
				QuotaValue:       100,
				FutureQuotaValue: ptr(int64(200)),
			}),
			`{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"subject":"project:x","description":"d","apiService":"svc","quotaMetric":"m","quotaId":"id","quotaDimensions":{"region":"us"},"quotaValue":100,"futureQuotaValue":200}]}`,
		},
		{
			"QuotaFailure (minimal)",
			NewQuotaFailure(),
			`{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[]}`,
		},
		{
			"PreconditionFailure (full)",
			NewPreconditionFailure(NewPreconditionViolation("TOS", "s", "d")),
			`{"@type":"type.googleapis.com/google.rpc.PreconditionFailure","violations":[{"type":"TOS","subject":"s","description":"d"}]}`,
		},
		{
			"PreconditionFailure (minimal)",
			NewPreconditionFailure(),
			`{"@type":"type.googleapis.com/google.rpc.PreconditionFailure","violations":[]}`,
		},
		{
			"BadRequest (full)",
			NewBadRequest(
				NewFieldViolation("a", "da", "RA"),
				NewFieldViolation("b", "db", "").WithLocalizedMessage("fr", "mauvais"),
			),
			`{"@type":"type.googleapis.com/google.rpc.BadRequest","fieldViolations":[` +
				`{"field":"a","description":"da","reason":"RA"},` +
				`{"field":"b","description":"db","localizedMessage":{"locale":"fr","message":"mauvais"}}]}`,
		},
		{
			"BadRequest (minimal)",
			NewBadRequest(),
			`{"@type":"type.googleapis.com/google.rpc.BadRequest","fieldViolations":[]}`,
		},
		{
			"RequestInfo (full)",
			NewRequestInfo("req-1", "serving"),
			`{"@type":"type.googleapis.com/google.rpc.RequestInfo","requestId":"req-1","servingData":"serving"}`,
		},
		{
			"RequestInfo (minimal)",
			NewRequestInfo("", ""),
			`{"@type":"type.googleapis.com/google.rpc.RequestInfo","requestId":""}`,
		},
		{
			"ResourceInfo (full)",
			NewResourceInfo("table", "users/1", "alice", "desc"),
			`{"@type":"type.googleapis.com/google.rpc.ResourceInfo","resourceType":"table","resourceName":"users/1","owner":"alice","description":"desc"}`,
		},
		{
			"ResourceInfo (minimal)",
			NewResourceInfo("", "", "", ""),
			`{"@type":"type.googleapis.com/google.rpc.ResourceInfo","resourceType":"","resourceName":""}`,
		},
		{
			"Help (full)",
			NewHelp(NewHelpLink("docs", "https://example.com")),
			`{"@type":"type.googleapis.com/google.rpc.Help","links":[{"description":"docs","url":"https://example.com"}]}`,
		},
		{
			"Help (minimal)",
			NewHelp(),
			`{"@type":"type.googleapis.com/google.rpc.Help","links":[]}`,
		},
		{
			"LocalizedMessage (full)",
			NewLocalizedMessage("en", "hi"),
			`{"@type":"type.googleapis.com/google.rpc.LocalizedMessage","locale":"en","message":"hi"}`,
		},
		{
			"LocalizedMessage (minimal)",
			NewLocalizedMessage("", ""),
			`{"@type":"type.googleapis.com/google.rpc.LocalizedMessage","locale":"","message":""}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Ensure marshaled JSON matches expected wire string.
			assertJSONString(t, tt.d, tt.want)
			// Ensure cloned detail marshals identically to original.
			assertJSONString(t, tt.d.clone(), tt.want)
		})
	}
}

func TestNewErrorInfo(t *testing.T) {
	// Invalid metadata always normalises to a nil map (cloneMetadata returns
	// nil for empty results), which omitempty then drops from the JSON.
	for name, in := range map[string]map[string]string{
		"nil":               nil,
		"empty":             {},
		"all keys invalid":  {"X": "1", "9": "2", "": "3"},
		"single char key":   {"x": "1"},
		"upper-first key":   {"Abc": "1"},
		"digit-first key":   {"1abc": "1"},
		"key with space":    {"has space": "1"},
		"key with dot":      {"has.dot": "1"},
		"65 char key":       {"a" + strings.Repeat("b", 64): "1"},
		"non-ascii key":     {"aé": "1"},
		"key with slash":    {"a/b": "1"},
		"key with at-sign":  {"a@b": "1"},
		"key with newline":  {"a\nb": "1"},
		"unicode lowercase": {"ñandú": "1"},
	} {
		t.Run("normalises to nil: "+name, func(t *testing.T) {
			d := NewErrorInfo("R", "d", in)

			// Ensure invalid or empty metadata normalises to a nil map.
			if d.Metadata != nil {
				t.Errorf("Metadata = %#v, want nil", d.Metadata)
			}

			// Ensure omitted metadata drops from marshaled JSON output.
			assertJSON(t, d, map[string]any{"@type": DetailErrorInfo, "reason": "R", "domain": "d"})
		})
	}

	t.Run("key validation boundaries", func(t *testing.T) {
		k64 := "a" + strings.Repeat("b", 63)
		k65 := "a" + strings.Repeat("b", 64)
		d := NewErrorInfo("R", "d", map[string]string{
			"valid_key":  "1",
			"valid-key2": "2",
			"aB":         "3", // minimum length (2)
			"a_":         "4",
			"a-":         "5",
			"a9":         "6",
			k64:          "7", // maximum length (64)
			// invalid:
			"x":  "x",
			k65:  "x",
			"Bd": "x",
			"_a": "x",
			"-a": "x",
		})
		want := map[string]string{
			"valid_key": "1", "valid-key2": "2", "aB": "3", "a_": "4", "a-": "5", "a9": "6", k64: "7",
		}

		// Ensure valid boundary keys are kept and invalid keys are filtered out.
		if !reflect.DeepEqual(d.Metadata, want) {
			t.Errorf("Metadata = %v, want %v", d.Metadata, want)
		}
	})

	t.Run("values are never validated", func(t *testing.T) {
		d := NewErrorInfo("R", "d", map[string]string{"key": ""})

		// Ensure empty metadata values are preserved.
		if v, ok := d.Metadata["key"]; !ok || v != "" {
			t.Errorf("empty value should be kept, got %v", d.Metadata)
		}
	})

	t.Run("input map is copied", func(t *testing.T) {
		in := map[string]string{"key": "v"}
		d := NewErrorInfo("R", "d", in)
		in["key"] = "mutated"
		in["extra"] = "new"

		// Ensure mutating caller map does not affect constructed metadata.
		if d.Metadata["key"] != "v" || len(d.Metadata) != 1 {
			t.Errorf("constructor aliases caller's map: %v", d.Metadata)
		}
	})

	t.Run("reason and domain are not validated here", func(t *testing.T) {
		// Reason validation belongs to New in error.go; the detail type is a
		// plain carrier and must not panic.
		d := NewErrorInfo("not a valid reason", "", nil)

		// Ensure reason and domain are stored as passed without validation.
		if d.Reason != "not a valid reason" || d.Domain != "" {
			t.Errorf("unexpected mutation: %+v", d)
		}
	})
}

func TestErrorInfoClone(t *testing.T) {
	t.Run("deep copy", func(t *testing.T) {
		orig := NewErrorInfo("R", "d", map[string]string{"key": "v"})
		c := orig.clone().(ErrorInfo)

		orig.Metadata["key"] = "mutated"
		orig.Metadata["added"] = "x"

		// Ensure mutating original metadata does not affect cloned metadata.
		if c.Metadata["key"] != "v" || len(c.Metadata) != 1 {
			t.Errorf("clone shares metadata with original: %v", c.Metadata)
		}

		c.Metadata["other"] = "y"

		// Ensure mutating cloned metadata does not affect original metadata.
		if _, ok := orig.Metadata["other"]; ok {
			t.Errorf("original saw clone's mutation")
		}
	})

	t.Run("filters invalid keys set directly on the struct", func(t *testing.T) {
		raw := ErrorInfo{Reason: "R", Domain: "d", Metadata: map[string]string{"Bad": "x", "good": "y"}}
		got := raw.clone().(ErrorInfo)

		// Ensure clone drops invalid metadata keys from raw struct literals.
		if _, ok := got.Metadata["Bad"]; ok {
			t.Errorf("clone kept invalid key")
		}
		// Ensure clone preserves valid metadata keys from raw struct literals.
		if got.Metadata["good"] != "y" {
			t.Errorf("clone lost valid key")
		}
		// Ensure clone does not mutate receiver's metadata map in place.
		if _, ok := raw.Metadata["Bad"]; !ok {
			t.Errorf("clone mutated receiver's map")
		}
	})

	t.Run("nil and all-invalid metadata become nil", func(t *testing.T) {
		// Ensure nil metadata stays nil after cloning.
		if m := (ErrorInfo{}).clone().(ErrorInfo).Metadata; m != nil {
			t.Errorf("nil metadata -> %#v", m)
		}
		// Ensure all invalid metadata normalises to nil after cloning.
		if m := (ErrorInfo{Metadata: map[string]string{"X": "1"}}).clone().(ErrorInfo).Metadata; m != nil {
			t.Errorf("all-invalid metadata -> %#v", m)
		}
	})

	t.Run("clones are independent of each other", func(t *testing.T) {
		orig := NewErrorInfo("R", "d", map[string]string{"key": "v"})
		a := orig.clone().(ErrorInfo)
		b := orig.clone().(ErrorInfo)
		a.Metadata["key"] = "a"
		b.Metadata["key"] = "b"

		// Ensure separate clones do not share mutable metadata maps.
		if orig.Metadata["key"] != "v" || a.Metadata["key"] != "a" || b.Metadata["key"] != "b" {
			t.Errorf("not independent: orig=%v a=%v b=%v", orig.Metadata, a.Metadata, b.Metadata)
		}
	})
}

func TestNewRetryInfo(t *testing.T) {
	// Ensure negative retry delays clamp to "0s" in wire JSON output.
	assertJSON(t, NewRetryInfo(-5*time.Second), map[string]any{
		"@type": DetailRetryInfo, "retryDelay": "0s",
	})
}

func TestFormatDelay(t *testing.T) {
	tests := []struct {
		name string
		d    time.Duration
		want string
	}{
		{"negative", -time.Second, "0s"},
		{"one negative nanosecond", -time.Nanosecond, "0s"},
		{"min int64", time.Duration(math.MinInt64), "0s"},
		{"one nanosecond", time.Nanosecond, "0.000000001s"},
		{"one microsecond", time.Microsecond, "0.000001s"},
		{"one millisecond", time.Millisecond, "0.001s"},
		{"ten milliseconds", 10 * time.Millisecond, "0.01s"},
		{"hundred milliseconds", 100 * time.Millisecond, "0.1s"},
		{"999999999ns", 999999999 * time.Nanosecond, "0.999999999s"},
		{"one second", time.Second, "1s"},
		{"trailing zeros trimmed", 2*time.Second + 250*time.Millisecond, "2.25s"},
		{"ninety seconds", 90 * time.Second, "90s"},
		{"one hour", time.Hour, "3600s"},
		{"full nanos", time.Second + 123456789*time.Nanosecond, "1.123456789s"},
		{"max duration", time.Duration(math.MaxInt64), "9223372036.854775807s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Ensure duration formats as a canonical proto3 seconds string.
			if got := formatDelay(tt.d); got != tt.want {
				t.Errorf("formatDelay(%v) = %q, want %q", tt.d, got, tt.want)
			}
		})
	}
}

func TestNewDebugInfo(t *testing.T) {
	t.Run("variadic slice is copied", func(t *testing.T) {
		stack := []string{"a", "b"}
		d := NewDebugInfo("x", stack...)
		stack[0] = "mutated"

		// Ensure mutating caller slice does not affect constructed StackEntries.
		if d.StackEntries[0] != "a" {
			t.Errorf("constructor aliases caller's slice")
		}
	})
}

func TestDebugInfoClone(t *testing.T) {
	orig := NewDebugInfo("x", "a", "b")
	c := orig.clone().(DebugInfo)
	orig.StackEntries[0] = "mutated"

	// Ensure mutating original StackEntries does not affect cloned StackEntries.
	if c.StackEntries[0] != "a" {
		t.Errorf("clone shares StackEntries with original")
	}

	c.StackEntries[1] = "changed"

	// Ensure mutating cloned StackEntries does not affect original StackEntries.
	if orig.StackEntries[1] != "b" {
		t.Errorf("original saw clone's mutation")
	}
}

func TestNewQuotaViolation(t *testing.T) {
	// Ensure constructor sets required subject and description fields.
	assertJSON(t, NewQuotaViolation("project:abc", "too many requests"), map[string]any{
		"subject": "project:abc", "description": "too many requests",
	})
}

func TestQuotaViolationClone(t *testing.T) {
	t.Run("deep copies map and pointer", func(t *testing.T) {
		orig := QuotaViolation{
			QuotaDimensions:  map[string]string{"k": "v"},
			FutureQuotaValue: ptr(int64(5)),
		}
		c := orig.clone()
		orig.QuotaDimensions["k"] = "mutated"
		*orig.FutureQuotaValue = 99

		// Ensure mutating original QuotaDimensions does not affect clone.
		if c.QuotaDimensions["k"] != "v" {
			t.Errorf("QuotaDimensions shared")
		}
		// Ensure mutating original FutureQuotaValue pointee does not affect clone.
		if *c.FutureQuotaValue != 5 {
			t.Errorf("FutureQuotaValue pointer shared")
		}
		// Ensure clone allocates a distinct FutureQuotaValue pointer.
		if c.FutureQuotaValue == orig.FutureQuotaValue {
			t.Errorf("FutureQuotaValue pointers are identical")
		}
	})

	t.Run("nil fields stay nil", func(t *testing.T) {
		c := QuotaViolation{}.clone()

		// Ensure nil map and pointer fields remain nil after cloning.
		if c.QuotaDimensions != nil || c.FutureQuotaValue != nil {
			t.Errorf("nil fields became non nil: %+v", c)
		}
	})

	t.Run("explicit zero future value preserved", func(t *testing.T) {
		// A pointer to 0 means "future quota is 0" and must survive cloning
		// and serialisation, unlike a nil pointer.
		c := QuotaViolation{FutureQuotaValue: ptr(int64(0))}.clone()

		// Ensure non nil pointer to zero is preserved by clone.
		if c.FutureQuotaValue == nil || *c.FutureQuotaValue != 0 {
			t.Fatalf("zero future value lost: %v", c.FutureQuotaValue)
		}
		// Ensure zero FutureQuotaValue serializes as 0 rather than being omitted.
		if got := toMap(t, c)["futureQuotaValue"]; got != float64(0) {
			t.Errorf("futureQuotaValue = %v, want 0", got)
		}
	})

	t.Run("does not mutate receiver", func(t *testing.T) {
		orig := QuotaViolation{QuotaDimensions: map[string]string{"k": "v"}, FutureQuotaValue: ptr(int64(1))}
		before := orig
		_ = orig.clone()

		// Ensure cloning leaves the original QuotaViolation value unchanged.
		if !reflect.DeepEqual(orig, before) {
			t.Errorf("receiver changed: %+v", orig)
		}
	})
}

func TestNewQuotaFailure(t *testing.T) {
	t.Run("multiple violations", func(t *testing.T) {
		qf := NewQuotaFailure(NewQuotaViolation("a", "da"), NewQuotaViolation("b", "db"))

		// Ensure multiple violations serialize in order inside violations array.
		assertJSON(t, qf, map[string]any{
			"@type": DetailQuotaFailure,
			"violations": []any{
				map[string]any{"subject": "a", "description": "da"},
				map[string]any{"subject": "b", "description": "db"},
			},
		})
	})

	t.Run("no violations initializes non nil slice", func(t *testing.T) {
		qf := NewQuotaFailure()

		// Ensure empty QuotaFailure initializes a non nil Violations slice.
		if qf.Violations == nil {
			t.Fatal("Violations is nil")
		}
	})

	t.Run("constructor deep copies inputs", func(t *testing.T) {
		v := QuotaViolation{Subject: "s", QuotaDimensions: map[string]string{"k": "v"}, FutureQuotaValue: ptr(int64(1))}
		in := []QuotaViolation{v}
		qf := NewQuotaFailure(in...)
		in[0].Subject = "mutated"
		v.QuotaDimensions["k"] = "mutated"
		*v.FutureQuotaValue = 42
		got := qf.Violations[0]

		// Ensure mutating caller slice, map, or pointer after construction has no effect.
		if got.Subject != "s" || got.QuotaDimensions["k"] != "v" || *got.FutureQuotaValue != 1 {
			t.Errorf("constructor shares state with input: %+v", got)
		}
	})
}

func TestQuotaFailureClone(t *testing.T) {
	orig := NewQuotaFailure(QuotaViolation{
		Subject: "s", QuotaDimensions: map[string]string{"k": "v"}, FutureQuotaValue: ptr(int64(1)),
	})
	c := orig.clone().(QuotaFailure)

	orig.Violations[0].Subject = "mutated"
	orig.Violations[0].QuotaDimensions["k"] = "mutated"
	*orig.Violations[0].FutureQuotaValue = 99

	got := c.Violations[0]

	// Ensure mutating original violation fields or nested values does not affect clone.
	if got.Subject != "s" || got.QuotaDimensions["k"] != "v" || *got.FutureQuotaValue != 1 {
		t.Errorf("clone shares state with original: %+v", got)
	}
}

func TestNewPreconditionFailure(t *testing.T) {
	t.Run("input slice is copied", func(t *testing.T) {
		in := []PreconditionViolation{NewPreconditionViolation("t", "s", "d")}
		pf := NewPreconditionFailure(in...)
		in[0].Subject = "mutated"

		// Ensure mutating caller slice after construction does not affect Violations.
		if pf.Violations[0].Subject != "s" {
			t.Errorf("constructor aliases input slice")
		}
	})
}

func TestPreconditionFailureClone(t *testing.T) {
	orig := NewPreconditionFailure(NewPreconditionViolation("t", "s", "d"))
	c := orig.clone().(PreconditionFailure)
	orig.Violations[0].Subject = "mutated"

	// Ensure mutating original Violations slice does not affect cloned Violations.
	if c.Violations[0].Subject != "s" {
		t.Errorf("clone shares slice with original")
	}
}

func TestNewFieldViolation(t *testing.T) {
	t.Run("empty reason omitted", func(t *testing.T) {
		// Ensure empty reason is omitted from marshaled FieldViolation JSON.
		assertJSON(t, NewFieldViolation("email", "must be valid", ""), map[string]any{
			"field": "email", "description": "must be valid",
		})
	})
}

func TestFieldViolationWithLocalizedMessage(t *testing.T) {
	base := NewFieldViolation("email", "bad", "R")
	loc := base.WithLocalizedMessage("fr-CA", "invalide")

	t.Run("receiver is not mutated", func(t *testing.T) {
		// Ensure WithLocalizedMessage does not mutate original receiver.
		if base.LocalizedMessage != nil {
			t.Errorf("WithLocalizedMessage mutated the receiver")
		}
	})

	t.Run("replaces previous message without touching it", func(t *testing.T) {
		again := loc.WithLocalizedMessage("de", "ungültig")

		// Ensure returned violation carries new localized message fields.
		if again.LocalizedMessage.Locale != "de" || again.LocalizedMessage.Message != "ungültig" {
			t.Errorf("got %+v", again.LocalizedMessage)
		}
		// Ensure previous localized message remains unchanged.
		if loc.LocalizedMessage.Locale != "fr-CA" {
			t.Errorf("earlier value mutated: %+v", loc.LocalizedMessage)
		}
		// Ensure replacement allocates a distinct LocalizedMessage pointer.
		if again.LocalizedMessage == loc.LocalizedMessage {
			t.Errorf("pointer reused")
		}
	})
}

func TestFieldViolationClone(t *testing.T) {
	t.Run("nil localized message", func(t *testing.T) {
		// Ensure nil LocalizedMessage stays nil after cloning.
		if c := (FieldViolation{Field: "f"}).clone(); c.LocalizedMessage != nil {
			t.Errorf("nil became non nil")
		}
	})

	t.Run("deep copies pointer", func(t *testing.T) {
		orig := NewFieldViolation("f", "d", "").WithLocalizedMessage("en", "hello")
		c := orig.clone()

		// Ensure clone allocates a distinct LocalizedMessage pointer.
		if c.LocalizedMessage == orig.LocalizedMessage {
			t.Fatal("clone shares LocalizedMessage pointer")
		}
		orig.LocalizedMessage.Message = "mutated"

		// Ensure mutating original LocalizedMessage does not affect clone.
		if c.LocalizedMessage.Message != "hello" {
			t.Errorf("clone saw original's mutation")
		}
	})

	t.Run("strips nested @type without touching the original", func(t *testing.T) {
		orig := FieldViolation{
			Field:            "f",
			LocalizedMessage: &LocalizedMessage{Type: DetailLocalizedMessage, Locale: "en", Message: "m"},
		}
		c := orig.clone()

		// Ensure clone clears @type on nested LocalizedMessage.
		if c.LocalizedMessage.Type != "" {
			t.Errorf("nested Type = %q, want empty", c.LocalizedMessage.Type)
		}
		// Ensure original nested LocalizedMessage Type is not mutated.
		if orig.LocalizedMessage.Type != DetailLocalizedMessage {
			t.Errorf("clone mutated original's nested Type")
		}
	})
}

func TestNewBadRequest(t *testing.T) {
	t.Run("empty initializes non nil slice", func(t *testing.T) {
		br := NewBadRequest()

		// Ensure empty BadRequest initializes a non nil FieldViolations slice.
		if br.FieldViolations == nil {
			t.Fatal("FieldViolations is nil")
		}
	})

	t.Run("deep copies input including nested message", func(t *testing.T) {
		in := []FieldViolation{NewFieldViolation("f", "d", "").WithLocalizedMessage("en", "hello")}
		br := NewBadRequest(in...)
		in[0].Field = "mutated"
		in[0].LocalizedMessage.Message = "mutated"
		got := br.FieldViolations[0]

		// Ensure mutating caller slice or nested LocalizedMessage does not affect BadRequest.
		if got.Field != "f" || got.LocalizedMessage.Message != "hello" {
			t.Errorf("constructor shares state with input: %+v / %+v", got, got.LocalizedMessage)
		}
	})

	t.Run("strips nested @type supplied by caller", func(t *testing.T) {
		lm := NewLocalizedMessage("en", "m") // has top-level Type stamped
		br := NewBadRequest(FieldViolation{Field: "f", LocalizedMessage: &lm})
		nested := toMap(t, br)["fieldViolations"].([]any)[0].(map[string]any)["localizedMessage"].(map[string]any)

		// Ensure nested localizedMessage omits @type on the wire.
		if _, ok := nested["@type"]; ok {
			t.Errorf("nested localizedMessage leaked @type: %v", nested)
		}
		// Ensure caller's top-level LocalizedMessage Type is not mutated.
		if lm.Type != DetailLocalizedMessage {
			t.Errorf("constructor mutated caller's LocalizedMessage")
		}
	})
}

func TestBadRequestClone(t *testing.T) {
	orig := NewBadRequest(NewFieldViolation("f", "d", "").WithLocalizedMessage("en", "hello"))
	c := orig.clone().(BadRequest)

	orig.FieldViolations[0].Field = "mutated"
	orig.FieldViolations[0].LocalizedMessage.Message = "mutated"

	got := c.FieldViolations[0]

	// Ensure mutating original violation or nested message does not affect clone.
	if got.Field != "f" || got.LocalizedMessage.Message != "hello" {
		t.Errorf("clone shares state with original: %+v", got)
	}
}

func TestNewRequestInfo(t *testing.T) {
	// Ensure empty servingData is omitted when requestId is set.
	assertJSON(t, NewRequestInfo("req-123", ""), map[string]any{
		"@type": DetailRequestInfo, "requestId": "req-123",
	})
}

func TestNewResourceInfo(t *testing.T) {
	// Ensure empty owner and description are omitted when required fields are set.
	assertJSON(t, NewResourceInfo("sql-table", "users/42", "", ""), map[string]any{
		"@type":        DetailResourceInfo,
		"resourceType": "sql-table",
		"resourceName": "users/42",
	})
}

func TestNewHelp(t *testing.T) {
	t.Run("input slice is copied", func(t *testing.T) {
		in := []HelpLink{NewHelpLink("a", "https://a")}
		h := NewHelp(in...)
		in[0].URL = "mutated"

		// Ensure mutating caller slice after construction does not affect Links.
		if h.Links[0].URL != "https://a" {
			t.Errorf("constructor aliases input slice")
		}
	})
}

func TestHelpClone(t *testing.T) {
	orig := NewHelp(NewHelpLink("a", "https://a"))
	c := orig.clone().(Help)
	orig.Links[0].URL = "mutated"

	// Ensure mutating original Links slice does not affect cloned Links.
	if c.Links[0].URL != "https://a" {
		t.Errorf("clone shares slice with original")
	}
}

func TestLocalizedMessageTypeOmittedWhenEmpty(t *testing.T) {
	// Ensure empty Type is omitted when marshaling a nested LocalizedMessage.
	assertJSON(t, LocalizedMessage{Locale: "en", Message: "m"}, map[string]any{
		"locale": "en", "message": "m",
	})
}

func TestLocalizedMessageCloneStampsType(t *testing.T) {
	// As a top-level detail, clone re-stamps the type even when it was cleared
	// (e.g. a value that came from a nested FieldViolation).
	c := LocalizedMessage{Locale: "en", Message: "m"}.clone()

	// Ensure clone stamps DetailLocalizedMessage when Type is empty.
	assertJSON(t, c, map[string]any{
		"@type": DetailLocalizedMessage, "locale": "en", "message": "m",
	})
}

func TestLocalizedMessageNestedVsTopLevelRoundTrip(t *testing.T) {
	// Taking a nested message out of a FieldViolation and promoting it to a
	// top-level detail must yield a correctly typed detail.
	fv := NewFieldViolation("f", "d", "").WithLocalizedMessage("en", "hi")
	top := fv.clone().LocalizedMessage

	// Ensure cloned nested LocalizedMessage has empty Type.
	if top.Type != "" {
		t.Fatalf("nested Type = %q, want empty", top.Type)
	}
	promoted := top.clone()

	// Ensure promoting nested message via clone stamps top-level @type.
	if got := toMap(t, promoted)["@type"]; got != DetailLocalizedMessage {
		t.Errorf("promoted @type = %v", got)
	}
}

func TestCloneSlice(t *testing.T) {
	t.Run("nil input returns non nil empty", func(t *testing.T) {
		got := cloneSlice[int](nil)

		// Ensure nil slice input returns a non nil empty slice.
		if got == nil || len(got) != 0 {
			t.Errorf("got %#v, want non nil empty slice", got)
		}
	})

	t.Run("copy is independent", func(t *testing.T) {
		in := []int{1, 2, 3}
		out := cloneSlice(in)
		in[0] = 99

		// Ensure mutating input slice does not alter copied elements.
		if !reflect.DeepEqual(out, []int{1, 2, 3}) {
			t.Errorf("got %v", out)
		}
	})
}

func TestCloneQuotaAndFieldViolationsNeverNil(t *testing.T) {
	// Ensure nil QuotaViolation slice clones to a non nil slice.
	if got := cloneQuotaViolations(nil); got == nil {
		t.Error("cloneQuotaViolations(nil) returned nil")
	}
	// Ensure nil FieldViolation slice clones to a non nil slice.
	if got := cloneFieldViolations(nil); got == nil {
		t.Error("cloneFieldViolations(nil) returned nil")
	}
	// Ensure empty QuotaViolation slice returns a non nil empty slice.
	if got := cloneQuotaViolations([]QuotaViolation{}); got == nil || len(got) != 0 {
		t.Errorf("cloneQuotaViolations(empty) = %#v", got)
	}
	// Ensure empty FieldViolation slice returns a non nil empty slice.
	if got := cloneFieldViolations([]FieldViolation{}); got == nil || len(got) != 0 {
		t.Errorf("cloneFieldViolations(empty) = %#v", got)
	}
}
