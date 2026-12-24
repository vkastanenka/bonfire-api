package httpio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"bonfire-api/internal/errs"

	"github.com/go-chi/chi/v5"
	"github.com/go-playground/form"
)

const (
	maxJSONBodyBytes = 1 << 20
	maxFormArraySize = 1000
	maxEchoedLen     = 128
)

var (
	ErrInvalidContentType = errs.InvalidArgument("INVALID_CONTENT_TYPE", "Missing or invalid Content-Type header; must be application/json.")
	ErrEmptyBody          = errs.InvalidArgument("EMPTY_REQUEST_BODY", "Request body cannot be empty.")
	ErrMalformedJSON      = errs.InvalidArgument("MALFORMED_JSON", "Malformed request body JSON syntax.")
	ErrTruncatedJSON      = errs.InvalidArgument("TRUNCATED_JSON", "Truncated or malformed JSON structure received.")
	ErrInvalidFieldType   = errs.InvalidArgument("INVALID_FIELD_TYPE", "Invalid data type provided for field.")
	ErrUnexpectedField    = errs.InvalidArgument("UNEXPECTED_FIELD", "Request payload contains unrecognized fields.")
	ErrMultipleJSONValues = errs.InvalidArgument("MULTIPLE_JSON_VALUES", "Request body must contain only a single JSON value.")
	ErrInvalidBody        = errs.InvalidArgument("INVALID_REQUEST_BODY", "Request body could not be processed.")
	ErrBodyTooLarge       = errs.ResourceExhausted("BODY_TOO_LARGE", "Request body exceeds size limit.")
	ErrRequestTimeout     = errs.DeadlineExceeded("REQUEST_TIMEOUT", "Request timed out.")
	ErrClientCancelled    = errs.Cancelled("CLIENT_CANCELLED", "Client cancelled the request.")

	ErrMalformedQuery     = errs.InvalidArgument("MALFORMED_QUERY_PARAMS", "Malformed query parameters.")
	ErrInvalidQueryParams = errs.InvalidArgument("INVALID_QUERY_PARAMS", "Invalid data type provided for query parameter(s).")
	ErrInvalidPathParams  = errs.InvalidArgument("INVALID_PATH_PARAMS", "Invalid data type provided in URL path parameters.")

	errInvalidDestination = errs.Internal("INVALID_CODE_CALL", "Destination must be a non-nil pointer to a struct.")
	errFormDecode         = errs.Internal("FORM_DECODE_FAILED", "Failed to decode request parameters.")
)

var (
	queryDecoder = newFormDecoder("query")
	pathDecoder  = newFormDecoder("path")
	tagCache     sync.Map // map[tagKey]*tagSet
)

func newFormDecoder(tag string) *form.Decoder {
	d := form.NewDecoder()
	d.SetTagName(tag)
	d.SetMaxArraySize(maxFormArraySize)
	return d
}

// validateDestination checks that dst is a non-nil pointer to a struct.
func validateDestination(dst any, funcName string) error {
	v := reflect.ValueOf(dst)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return errInvalidDestination.WithMetadata(map[string]string{"function_name": funcName})
	}
	return nil
}

// decodeJSON decodes exactly one JSON object from the request body into dst.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if err := validateDestination(dst, "DecodeJSON"); err != nil {
		return err
	}
	if err := requireJSONContentType(r); err != nil {
		return err
	}

	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes))
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		if e := transportError(r, err); e != nil {
			return e
		}
		return payloadError(err)
	}

	// Only whitespace may follow the first value.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if e := transportError(r, err); e != nil {
			return e
		}
		return ErrMultipleJSONValues
	}
	return nil
}

func requireJSONContentType(r *http.Request) error {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	charset := params["charset"]
	if err != nil || mediaType != "application/json" || (charset != "" && !strings.EqualFold(charset, "utf-8")) {
		return ErrInvalidContentType.WithMetadata(map[string]string{"expected_content_type": "application/json"})
	}
	return nil
}

// transportError maps failures of the request itself (context, size limit,
// network timeout) rather than of the payload. It returns nil otherwise.
func transportError(r *http.Request, err error) *errs.Error {
	if ctxErr := r.Context().Err(); ctxErr != nil {
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			return ErrRequestTimeout.WithCause(ctxErr)
		}
		return ErrClientCancelled.WithCause(ctxErr)
	}

	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return ErrBodyTooLarge.With(errs.Config{
			Metadata: map[string]string{"max_bytes": strconv.FormatInt(maxErr.Limit, 10)},
			Cause:    err,
		})
	}

	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return ErrRequestTimeout.WithCause(err)
	}
	return nil
}

// payloadError maps a JSON decode failure caused by the client's payload.
func payloadError(err error) error {
	var (
		syntaxErr *json.SyntaxError
		typeErr   *json.UnmarshalTypeError
	)

	switch {
	case errors.Is(err, io.EOF):
		return ErrEmptyBody.With(errs.Config{
			Details: violation("body", "Request body cannot be empty.", "REQUIRED"),
			Cause:   err,
		})

	case errors.Is(err, io.ErrUnexpectedEOF):
		return ErrTruncatedJSON.WithCause(err)

	case errors.As(err, &syntaxErr):
		return ErrMalformedJSON.With(errs.Config{
			Metadata: map[string]string{"offset": strconv.FormatInt(syntaxErr.Offset, 10)},
			Cause:    err,
		})

	case errors.As(err, &typeErr):
		field := typeErr.Field
		if field == "" {
			field = "body"
		}
		want := jsonType(typeErr.Type)
		return ErrInvalidFieldType.With(errs.Config{
			Metadata: map[string]string{"field": field, "expected_type": want},
			Details:  violation(field, "Must be "+withArticle(want)+".", "TYPE_MISMATCH"),
			Cause:    err,
		})
	}

	// encoding/json has no typed error for unknown fields.
	if rest, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		name := rest
		if unquoted, uerr := strconv.Unquote(rest); uerr == nil {
			name = unquoted
		}
		name = truncate(name, maxEchoedLen)
		return ErrUnexpectedField.With(errs.Config{
			Metadata: map[string]string{"field": name},
			Details:  violation(name, "Unknown field present in request body.", "UNEXPECTED_FIELD"),
			Cause:    err,
		})
	}

	// Remaining errors come from custom unmarshalers rejecting client input.
	return ErrInvalidBody.WithCause(err)
}

// decodeQuery decodes the query string into dst using its "query" tags.
func decodeQuery(r *http.Request, dst any) error {
	if err := validateDestination(dst, "DecodeQuery"); err != nil {
		return err
	}

	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return ErrMalformedQuery.WithCause(err)
	}

	values = onlyTagged(values, tagNames(reflect.TypeOf(dst).Elem(), "query"))
	for key := range values {
		if !balancedBrackets(key) {
			return ErrMalformedQuery.WithMetadata(map[string]string{"param": truncate(key, maxEchoedLen)})
		}
	}
	if len(values) == 0 {
		return nil
	}

	if err := formDecode(queryDecoder, dst, values); err != nil {
		return mapFormError(err, ErrInvalidQueryParams)
	}
	return nil
}

// decodePath decodes chi URL parameters into dst using its "path" tags.
func decodePath(r *http.Request, dst any) error {
	if err := validateDestination(dst, "DecodePath"); err != nil {
		return err
	}

	names := tagNames(reflect.TypeOf(dst).Elem(), "path").list
	values := make(url.Values, len(names))
	for _, name := range names {
		if v := chi.URLParam(r, name); v != "" {
			values.Set(name, v)
		}
	}
	if len(values) == 0 {
		return nil
	}

	if err := formDecode(pathDecoder, dst, values); err != nil {
		return mapFormError(err, ErrInvalidPathParams)
	}
	return nil
}

// formDecode runs the decoder, converting its panics into errors.
func formDecode(d *form.Decoder, dst any, values url.Values) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("form decoder panic: %v", r)
		}
	}()
	return d.Decode(dst, values)
}

// balancedBrackets mirrors the form decoder's bracket rules, which panic on
// a "]" without "[" or a "[" left open.
func balancedBrackets(key string) bool {
	open := false
	for i := 0; i < len(key); i++ {
		switch key[i] {
		case '[':
			open = true
		case ']':
			if !open {
				return false
			}
			open = false
		}
	}
	return !open
}

// mapFormError turns form decode errors into sorted field violations without
// echoing the library's Go-typed messages.
func mapFormError(err error, invalid *errs.Error) error {
	var decodeErrs form.DecodeErrors
	if !errors.As(err, &decodeErrs) {
		return errFormDecode.WithCause(err)
	}

	fields := make([]string, 0, len(decodeErrs))
	for field := range decodeErrs {
		fields = append(fields, field)
	}
	slices.Sort(fields)

	violations := make([]errs.FieldViolation, len(fields))
	for i, field := range fields {
		violations[i] = errs.NewFieldViolation(field, "Invalid value format.", "INVALID_FORMAT")
	}

	return invalid.With(errs.Config{
		Details: []errs.Detail{errs.NewBadRequest(violations...)},
		Cause:   err,
	})
}

type tagKey struct {
	typ reflect.Type
	tag string
}

type tagSet struct {
	list []string
	set  map[string]struct{}
}

// tagNames returns the names declared by tag on t's fields, including
// embedded structs. Results are cached per type and tag.
func tagNames(t reflect.Type, tag string) *tagSet {
	key := tagKey{t, tag}
	if cached, ok := tagCache.Load(key); ok {
		return cached.(*tagSet)
	}

	ts := &tagSet{set: map[string]struct{}{}}
	collectTags(t, tag, ts, map[reflect.Type]bool{})

	actual, _ := tagCache.LoadOrStore(key, ts)
	return actual.(*tagSet)
}

func collectTags(t reflect.Type, tag string, ts *tagSet, seen map[reflect.Type]bool) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return
	}
	seen[t] = true

	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous {
			collectTags(f.Type, tag, ts, seen)
			continue
		}

		name, _, _ := strings.Cut(f.Tag.Get(tag), ",")
		if name == "" || name == "-" {
			continue
		}
		if _, dup := ts.set[name]; !dup {
			ts.set[name] = struct{}{}
			ts.list = append(ts.list, name)
		}
	}
}

// onlyTagged keeps keys whose root name ("a" in "a.b" or "a[0]") is a tagged
// field, since form would otherwise bind untagged fields by Go name.
func onlyTagged(values url.Values, names *tagSet) url.Values {
	out := make(url.Values, len(values))
	for key, vs := range values {
		root := key
		if i := strings.IndexAny(key, ".["); i >= 0 {
			root = key[:i]
		}
		if _, ok := names.set[root]; ok {
			out[key] = vs
		}
	}
	return out
}

func violation(field, description, reason string) []errs.Detail {
	return []errs.Detail{errs.NewBadRequest(errs.NewFieldViolation(field, description, reason))}
}

// jsonType names the JSON type a Go type is decoded from.
func jsonType(t reflect.Type) string {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil {
		return "value"
	}
	switch k := t.Kind(); {
	case k == reflect.String:
		return "string"
	case k == reflect.Bool:
		return "boolean"
	case k >= reflect.Int && k <= reflect.Uintptr:
		return "integer"
	case k == reflect.Float32 || k == reflect.Float64:
		return "number"
	case k == reflect.Slice || k == reflect.Array:
		return "array"
	case k == reflect.Map || k == reflect.Struct:
		return "object"
	default:
		return "value"
	}
}

func withArticle(s string) string {
	if strings.ContainsRune("aeiou", rune(s[0])) {
		return "an " + s
	}
	return "a " + s
}

// truncate shortens client-supplied text echoed back in errors.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "..."
}
