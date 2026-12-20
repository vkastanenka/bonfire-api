package httpio

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"bonfire-api/internal/errs"

	"github.com/go-chi/chi/v5"
)

type payload struct {
	Name  string    `json:"name"`
	Count int       `json:"count"`
	Tags  []string  `json:"tags"`
	At    time.Time `json:"at"`
	Inner struct {
		Flag bool `json:"flag"`
	} `json:"inner"`
}

func jsonReq(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func appErr(t *testing.T, err error) *errs.Error {
	t.Helper()
	e := errs.As(err)
	if e == nil {
		t.Fatalf("want *errs.Error, got %T: %v", err, err)
	}
	return e
}

func violations(t *testing.T, e *errs.Error) []errs.FieldViolation {
	t.Helper()
	for _, d := range e.Details() {
		if br, ok := d.(errs.BadRequest); ok {
			return br.FieldViolations
		}
	}
	return nil
}

func TestDecodeJSON_Valid(t *testing.T) {
	var p payload
	err := decodeJSON(httptest.NewRecorder(), jsonReq(`{"name":"x","count":2,"tags":["a"],"at":"2026-01-02T03:04:05Z"}`+"  \n\n"), &p)
	if err != nil || p.Name != "x" || p.Count != 2 || len(p.Tags) != 1 || p.At.Year() != 2026 {
		t.Fatalf("err=%v p=%+v", err, p)
	}
}

func TestDecodeJSON_Errors(t *testing.T) {
	big := strings.Repeat("x", maxJSONBodyBytes+1)
	cases := []struct {
		name       string
		body       string
		reason     string
		code       errs.Code
		field      string // expected violation field, if any
		desc       string // expected violation description, if any
		wantMeta   map[string]string
		wantNoMeta []string
	}{
		{name: "empty", body: ``, reason: "EMPTY_REQUEST_BODY", code: errs.CodeInvalidArgument, field: "body"},
		{name: "whitespace only", body: " \n\t ", reason: "EMPTY_REQUEST_BODY", code: errs.CodeInvalidArgument, field: "body"},
		{name: "truncated", body: `{"name":`, reason: "TRUNCATED_JSON", code: errs.CodeInvalidArgument},
		{name: "truncated string", body: `{"name":"abc`, reason: "TRUNCATED_JSON", code: errs.CodeInvalidArgument},
		{name: "syntax", body: `{name:1}`, reason: "MALFORMED_JSON", code: errs.CodeInvalidArgument, wantMeta: map[string]string{"offset": "2"}},

		{name: "stray closing brace", body: `{"name":"x"}}`, reason: "MULTIPLE_JSON_VALUES", code: errs.CodeInvalidArgument},
		{name: "stray closing bracket", body: `{"name":"x"}]`, reason: "MULTIPLE_JSON_VALUES", code: errs.CodeInvalidArgument},
		{name: "second object", body: `{"name":"x"} {"name":"y"}`, reason: "MULTIPLE_JSON_VALUES", code: errs.CodeInvalidArgument},
		{name: "trailing number", body: `{"name":"x"} 5`, reason: "MULTIPLE_JSON_VALUES", code: errs.CodeInvalidArgument},
		{name: "trailing garbage", body: `{"name":"x"} garbage`, reason: "MULTIPLE_JSON_VALUES", code: errs.CodeInvalidArgument},
		{name: "trailing unterminated string", body: `{"name":"x"} "abc`, reason: "MULTIPLE_JSON_VALUES", code: errs.CodeInvalidArgument},

		{name: "int field gets string", body: `{"count":"two"}`, reason: "INVALID_FIELD_TYPE", code: errs.CodeInvalidArgument, field: "count", desc: "Must be an integer.", wantMeta: map[string]string{"field": "count", "expected_type": "integer"}},
		{name: "int field gets float", body: `{"count":1.5}`, reason: "INVALID_FIELD_TYPE", code: errs.CodeInvalidArgument, field: "count", desc: "Must be an integer."},
		{name: "string field gets number", body: `{"name":5}`, reason: "INVALID_FIELD_TYPE", code: errs.CodeInvalidArgument, field: "name", desc: "Must be a string."},
		{name: "array field gets string", body: `{"tags":"x"}`, reason: "INVALID_FIELD_TYPE", code: errs.CodeInvalidArgument, field: "tags", desc: "Must be an array."},
		{name: "nested bool gets number", body: `{"inner":{"flag":5}}`, reason: "INVALID_FIELD_TYPE", code: errs.CodeInvalidArgument, field: "inner.flag", desc: "Must be a boolean."},
		{name: "top level array", body: `[]`, reason: "INVALID_FIELD_TYPE", code: errs.CodeInvalidArgument, field: "body", desc: "Must be an object."},
		{name: "top level string", body: `"x"`, reason: "INVALID_FIELD_TYPE", code: errs.CodeInvalidArgument, field: "body", desc: "Must be an object."},

		{name: "unknown field", body: `{"bogus":1}`, reason: "UNEXPECTED_FIELD", code: errs.CodeInvalidArgument, field: "bogus", wantMeta: map[string]string{"field": "bogus"}},
		{name: "unknown field with escapes", body: `{"a\"b":1}`, reason: "UNEXPECTED_FIELD", code: errs.CodeInvalidArgument, field: `a"b`},
		{name: "unknown field is truncated", body: `{"` + strings.Repeat("k", 500) + `":1}`, reason: "UNEXPECTED_FIELD", code: errs.CodeInvalidArgument, field: strings.Repeat("k", maxEchoedLen) + "..."},

		{name: "unmarshaler rejects value", body: `{"at":"nope"}`, reason: "INVALID_REQUEST_BODY", code: errs.CodeInvalidArgument},

		{name: "body too large", body: `{"name":"` + big + `"}`, reason: "BODY_TOO_LARGE", code: errs.CodeResourceExhausted, wantMeta: map[string]string{"max_bytes": strconv.Itoa(maxJSONBodyBytes)}},
		{name: "too large only after the first value", body: `{}` + strings.Repeat(" ", maxJSONBodyBytes), reason: "BODY_TOO_LARGE", code: errs.CodeResourceExhausted},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var p payload
			e := appErr(t, decodeJSON(httptest.NewRecorder(), jsonReq(c.body), &p))
			if e.Reason() != c.reason || e.Code() != c.code {
				t.Fatalf("got %v/%s, want %v/%s (%v)", e.Code(), e.Reason(), c.code, c.reason, e)
			}
			if c.field != "" {
				vs := violations(t, e)
				if len(vs) != 1 || vs[0].Field != c.field || (c.desc != "" && vs[0].Description != c.desc) {
					t.Fatalf("violations = %+v, want field %q desc %q", vs, c.field, c.desc)
				}
			}
			for k, v := range c.wantMeta {
				if got := e.Metadata()[k]; got != v {
					t.Errorf("metadata[%q] = %q, want %q", k, got, v)
				}
			}
		})
	}
}

func TestDecodeJSON_ContentType(t *testing.T) {
	ok := []string{"application/json", "application/json; charset=utf-8", "APPLICATION/JSON", "application/json;charset=UTF-8"}
	bad := []string{"", "text/plain", "application/jsonx", "application/x-www-form-urlencoded", "application/json; charset=iso-8859-1", "application/json; ;", "json"}

	for _, ct := range ok {
		t.Run("ok/"+ct, func(t *testing.T) {
			r := jsonReq(`{}`)
			r.Header.Set("Content-Type", ct)
			if err := decodeJSON(httptest.NewRecorder(), r, &payload{}); err != nil {
				t.Fatalf("err = %v", err)
			}
		})
	}
	for _, ct := range bad {
		t.Run("bad/"+ct, func(t *testing.T) {
			r := jsonReq(`{}`)
			r.Header.Set("Content-Type", ct)
			e := appErr(t, decodeJSON(httptest.NewRecorder(), r, &payload{}))
			if e.Reason() != "INVALID_CONTENT_TYPE" || e.Metadata()["expected_content_type"] != "application/json" {
				t.Fatalf("err = %v meta=%v", e, e.Metadata())
			}
		})
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return false }

func TestDecodeJSON_RequestFailures(t *testing.T) {
	req := func(ctx context.Context, body io.Reader) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/", body).WithContext(ctx)
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancel2 := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel2()

	cases := []struct {
		name   string
		r      *http.Request
		reason string
		code   errs.Code
	}{
		{"client cancelled", req(cancelled, iotest.ErrReader(io.ErrClosedPipe)), "CLIENT_CANCELLED", errs.CodeCancelled},
		{"context deadline", req(expired, iotest.ErrReader(io.ErrClosedPipe)), "REQUEST_TIMEOUT", errs.CodeDeadlineExceeded},
		{"network read timeout", req(context.Background(), iotest.ErrReader(timeoutErr{})), "REQUEST_TIMEOUT", errs.CodeDeadlineExceeded},
		{"other read failure is a client error", req(context.Background(), iotest.ErrReader(errors.New("boom"))), "INVALID_REQUEST_BODY", errs.CodeInvalidArgument},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := appErr(t, decodeJSON(httptest.NewRecorder(), c.r, &payload{}))
			if e.Reason() != c.reason || e.Code() != c.code {
				t.Fatalf("got %v/%s, want %v/%s", e.Code(), e.Reason(), c.code, c.reason)
			}
			if errors.Unwrap(e) == nil {
				t.Error("cause was dropped")
			}
		})
	}
}

func TestInvalidDestination(t *testing.T) {
	var n int
	for name, dst := range map[string]any{"nil": nil, "struct value": payload{}, "pointer to non-struct": &n, "nil pointer": (*payload)(nil)} {
		t.Run(name, func(t *testing.T) {
			for fn, call := range map[string]func() error{
				"DecodeJSON":  func() error { return decodeJSON(httptest.NewRecorder(), jsonReq(`{}`), dst) },
				"DecodeQuery": func() error { return decodeQuery(httptest.NewRequest("GET", "/", nil), dst) },
				"DecodePath":  func() error { return decodePath(httptest.NewRequest("GET", "/", nil), dst) },
			} {
				e := appErr(t, call())
				if e.Code() != errs.CodeInternal || e.Reason() != "INVALID_CODE_CALL" || e.Metadata()["function_name"] != fn {
					t.Errorf("%s: %v meta=%v", fn, e, e.Metadata())
				}
			}
		})
	}
}

func TestSentinelsAreNotMutated(t *testing.T) {
	for _, s := range []*errs.Error{ErrUnexpectedField, ErrInvalidFieldType, ErrBodyTooLarge, ErrEmptyBody, ErrInvalidContentType} {
		if len(s.Details()) != 0 || len(s.Metadata()) != 0 || errors.Unwrap(s) != nil {
			t.Errorf("%v was mutated", s)
		}
	}
	_ = decodeJSON(httptest.NewRecorder(), jsonReq(`{"x":1}`), &payload{})
	if len(ErrUnexpectedField.Details()) != 0 || len(ErrUnexpectedField.Metadata()) != 0 {
		t.Fatal("ErrUnexpectedField mutated by a decode")
	}
	if e := appErr(t, decodeJSON(httptest.NewRecorder(), jsonReq(`{"x":1}`), &payload{})); !errors.Is(e, ErrUnexpectedField) {
		t.Fatal("errors.Is must match the sentinel")
	}
}

type listQuery struct {
	Limit  int     `query:"limit"`
	Cursor *string `query:"cursor"`
	IDs    []int   `query:"ids"`
	Secret string
	Filter struct {
		Name string `query:"name"`
	} `query:"filter"`
}

func queryReq(rawQuery string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.URL.RawQuery = rawQuery
	return r
}

func TestDecodeQuery(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		var q listQuery
		if err := decodeQuery(queryReq("limit=5&cursor=abc&ids=1&ids=2&filter.name=x"), &q); err != nil {
			t.Fatal(err)
		}
		if q.Limit != 5 || q.Cursor == nil || *q.Cursor != "abc" || !reflect.DeepEqual(q.IDs, []int{1, 2}) || q.Filter.Name != "x" {
			t.Fatalf("q = %+v", q)
		}
	})
	t.Run("empty query keeps defaults", func(t *testing.T) {
		q := listQuery{Limit: 50}
		if err := decodeQuery(queryReq(""), &q); err != nil || q.Limit != 50 {
			t.Fatalf("err=%v q=%+v", err, q)
		}
	})
	t.Run("unknown params are ignored", func(t *testing.T) {
		q := listQuery{Limit: 50}
		if err := decodeQuery(queryReq("utm_source=x&limit=7"), &q); err != nil || q.Limit != 7 {
			t.Fatalf("err=%v q=%+v", err, q)
		}
	})
	t.Run("untagged fields cannot be bound", func(t *testing.T) {
		var q listQuery
		if err := decodeQuery(queryReq("Secret=pwned&Limit=9&Cursor=c"), &q); err != nil {
			t.Fatal(err)
		}
		if q.Secret != "" || q.Limit != 0 || q.Cursor != nil {
			t.Fatalf("mass assignment: %+v", q)
		}
	})
	t.Run("type errors are sorted and do not leak Go types", func(t *testing.T) {
		var q listQuery
		e := appErr(t, decodeQuery(queryReq("limit=abc&ids[0]=zz&cursor=ok"), &q))
		if e.Reason() != "INVALID_QUERY_PARAMS" || e.Code() != errs.CodeInvalidArgument {
			t.Fatalf("err = %v", e)
		}
		vs := violations(t, e)
		if len(vs) != 2 || vs[0].Field != "ids[0]" || vs[1].Field != "limit" {
			t.Fatalf("violations = %+v", vs)
		}
		for _, v := range vs {
			if v.Reason != "INVALID_FORMAT" || strings.ContainsAny(v.Description, "'") || strings.Contains(v.Description, "Namespace") || strings.Contains(v.Description, "int") {
				t.Errorf("leaky or malformed violation: %+v", v)
			}
		}
	})
	t.Run("oversized array index is rejected", func(t *testing.T) {
		var q listQuery
		e := appErr(t, decodeQuery(queryReq("ids["+strconv.Itoa(maxFormArraySize+1)+"]=1"), &q))
		if e.Reason() != "INVALID_QUERY_PARAMS" || len(q.IDs) > maxFormArraySize {
			t.Fatalf("err=%v len=%d", e, len(q.IDs))
		}
	})
	for _, raw := range []string{"a=%zz", "a=1;b=2", "%zz=1", "ids[=1", "ids[0]]=1", "ids[0][=1", "ids[1=2&limit=1"} {
		t.Run("malformed/"+raw, func(t *testing.T) {
			e := appErr(t, decodeQuery(queryReq(raw), &listQuery{}))
			if e.Reason() != "MALFORMED_QUERY_PARAMS" || e.Code() != errs.CodeInvalidArgument {
				t.Fatalf("err = %v", e)
			}
		})
	}
	t.Run("parse failures keep their cause", func(t *testing.T) {
		if e := appErr(t, decodeQuery(queryReq("a=%zz"), &listQuery{})); errors.Unwrap(e) == nil {
			t.Fatal("cause dropped")
		}
	})
	t.Run("stray bracket in an unknown key is ignored", func(t *testing.T) {
		q := listQuery{Limit: 50}
		if err := decodeQuery(queryReq("ids]=1&limit=4"), &q); err != nil || q.Limit != 4 {
			t.Fatalf("err=%v q=%+v", err, q)
		}
	})
	t.Run("unbalanced brackets on unknown params never reach the decoder", func(t *testing.T) {
		q := listQuery{Limit: 50}
		if err := decodeQuery(queryReq("other[=1&limit=3"), &q); err != nil || q.Limit != 3 {
			t.Fatalf("err=%v q=%+v", err, q)
		}
	})
	t.Run("nested untagged fields are still bound by Go name", func(t *testing.T) {
		var q struct {
			Filter struct {
				Name string `query:"name"`
				Raw  string
			} `query:"filter"`
		}
		_ = decodeQuery(queryReq("filter.Raw=x"), &q)
		t.Logf("known limitation: nested untagged field bound = %q (tag every nested field)", q.Filter.Raw)
	})
}

type pathParams struct {
	ChannelID string `path:"channelId"`
	MessageID int64  `path:"messageId"`
	Ignored   string
}

func servePath(t *testing.T, pattern, target string, dst any) error {
	t.Helper()
	var got error
	router := chi.NewRouter()
	router.Get(pattern, func(w http.ResponseWriter, r *http.Request) { got = decodePath(r, dst) })
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	if rec.Code == http.StatusNotFound {
		t.Fatalf("route %q did not match %q", pattern, target)
	}
	return got
}

func TestDecodePath(t *testing.T) {
	const route = "/channels/{channelId}/messages/{messageId}"

	t.Run("valid", func(t *testing.T) {
		var p pathParams
		if err := servePath(t, route, "/channels/abc/messages/42", &p); err != nil || p.ChannelID != "abc" || p.MessageID != 42 {
			t.Fatalf("err=%v p=%+v", err, p)
		}
	})
	t.Run("type error names the tag", func(t *testing.T) {
		var p pathParams
		e := appErr(t, servePath(t, route, "/channels/abc/messages/nope", &p))
		vs := violations(t, e)
		if e.Reason() != "INVALID_PATH_PARAMS" || len(vs) != 1 || vs[0].Field != "messageId" || vs[0].Reason != "INVALID_FORMAT" {
			t.Fatalf("err=%v vs=%+v", e, vs)
		}
	})
	t.Run("no path tags is a no-op", func(t *testing.T) {
		type none struct{ X string }
		p := none{X: "keep"}
		if err := servePath(t, route, "/channels/abc/messages/1", &p); err != nil || p.X != "keep" {
			t.Fatalf("err=%v p=%+v", err, p)
		}
	})
	t.Run("embedded struct tags are used", func(t *testing.T) {
		type Base struct {
			ChannelID string `path:"channelId"`
		}
		var p struct {
			Base
			MessageID int64 `path:"messageId"`
		}
		if err := servePath(t, route, "/channels/abc/messages/9", &p); err != nil || p.ChannelID != "abc" || p.MessageID != 9 {
			t.Fatalf("err=%v p=%+v", err, p)
		}
	})
	t.Run("route without the param leaves zero value", func(t *testing.T) {
		var p pathParams
		if err := servePath(t, "/channels/{channelId}", "/channels/abc", &p); err != nil || p.ChannelID != "abc" || p.MessageID != 0 {
			t.Fatalf("err=%v p=%+v", err, p)
		}
	})
}

func TestTagNames(t *testing.T) {
	type node struct {
		*node
		ID string `path:"id,omitempty"`
	}
	type mixed struct {
		A string `path:"a"`
		B string `path:"-"`
		C string
		D string `path:"a"`
		E string `path:"e"`
	}

	if got := tagNames(reflect.TypeOf(node{}), "path").list; !reflect.DeepEqual(got, []string{"id"}) {
		t.Errorf("self-referential embedding: %v", got)
	}
	if got := tagNames(reflect.TypeOf(mixed{}), "path").list; !reflect.DeepEqual(got, []string{"a", "e"}) {
		t.Errorf("mixed: %v", got)
	}
	if tagNames(reflect.TypeOf(mixed{}), "path") != tagNames(reflect.TypeOf(mixed{}), "path") {
		t.Error("result is not cached")
	}
	if len(tagNames(reflect.TypeOf(mixed{}), "query").list) != 0 {
		t.Error("tags of different kinds must not mix")
	}
}

func TestTagNamesConcurrent(t *testing.T) {
	type req struct {
		A string `query:"a"`
		B string `query:"b"`
	}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				var q req
				if err := decodeQuery(queryReq("a=1&b=2&c=3"), &q); err != nil || q.A != "1" || q.B != "2" {
					t.Errorf("err=%v q=%+v", err, q)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestFormDecodeRecoversPanics(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)

	var q listQuery
	err := formDecode(queryDecoder, &q, url.Values{"ids[": {"1"}})
	if err == nil || !strings.Contains(err.Error(), "form decoder panic") {
		t.Fatalf("err = %v", err)
	}
	if e := appErr(t, mapFormError(err, ErrInvalidQueryParams)); e.Code() != errs.CodeInternal || e.Reason() != "FORM_DECODE_FAILED" {
		t.Fatalf("a recovered panic must surface as an internal error: %v", e)
	}
}

func TestBalancedBrackets(t *testing.T) {
	for key, want := range map[string]bool{
		"a": true, "a[0]": true, "a[0][1]": true, "a[b].c": true, "a[": false, "a]": false,
		"[": false, "]": false, "a[0]]": false, "[]": true, "a[[0]": true,
	} {
		if got := balancedBrackets(key); got != want {
			t.Errorf("balancedBrackets(%q) = %v, want %v", key, got, want)
		}
	}
}

func TestHelpers(t *testing.T) {
	for in, want := range map[string]string{"integer": "an integer", "object": "an object", "array": "an array", "string": "a string", "number": "a number", "boolean": "a boolean"} {
		if got := withArticle(in); got != want {
			t.Errorf("withArticle(%q) = %q", in, got)
		}
	}
	types := map[reflect.Type]string{
		reflect.TypeOf(""): "string", reflect.TypeOf(true): "boolean", reflect.TypeOf(int8(0)): "integer",
		reflect.TypeOf(uint(0)): "integer", reflect.TypeOf(1.5): "number", reflect.TypeOf([]int{}): "array",
		reflect.TypeOf([2]int{}): "array", reflect.TypeOf(map[string]int{}): "object", reflect.TypeOf(payload{}): "object",
		reflect.TypeOf((*int)(nil)): "integer", reflect.TypeOf(func() {}): "value", nil: "value",
	}
	for typ, want := range types {
		if got := jsonType(typ); got != want {
			t.Errorf("jsonType(%v) = %q, want %q", typ, got, want)
		}
	}
	if got := truncate("héllo wörld", 2); got != "h..." {
		t.Errorf("truncate must not split a rune: %q", got)
	}
	if got := truncate("short", 10); got != "short" {
		t.Errorf("truncate = %q", got)
	}
}

func FuzzDecodeJSON(f *testing.F) {
	for _, s := range []string{``, `{}`, `{"name":"x"}`, `{"count":"x"}`, `{"at":"nope"}`, `{"a":1}}`, `[]`, `null`, "\xff\xfe", `{"inner":{"flag":1}}`, `{"tags":[1]}`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) {
		err := decodeJSON(httptest.NewRecorder(), jsonReq(body), &payload{})
		if err == nil {
			return
		}
		e := errs.As(err)
		if e == nil || e.Code() == errs.CodeInternal || e.Code() == errs.CodeUnknown {
			t.Fatalf("client input must never produce an internal error: body=%q err=%v", body, err)
		}
	})
}

func FuzzDecodeQuery(f *testing.F) {
	for _, s := range []string{"", "limit=5", "limit=abc", "ids[99999]=1", "filter.name=x", "a=%zz", "ids[0]=1&ids[1]=x", "Secret=1", "[=1", ".=1", "ids[=1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		u, err := url.Parse("http://x/?" + raw)
		if err != nil {
			t.Skip()
		}
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.URL.RawQuery = u.RawQuery
		err = decodeQuery(r, &listQuery{})
		if err == nil {
			return
		}
		if e := errs.As(err); e == nil || e.Code() != errs.CodeInvalidArgument {
			t.Fatalf("query=%q err=%v", raw, err)
		}
	})
}
