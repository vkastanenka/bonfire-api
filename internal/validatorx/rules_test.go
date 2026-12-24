package validatorx

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// reasonRE matches AIP-193 UPPER_SNAKE_CASE violation reasons.
var reasonRE = regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*$`)

// viol represents a single expected field violation.
type viol struct{ Field, Reason, Message string }

func ptr[T any](v T) *T { return &v }

// one builds a pointer to a single-field anonymous struct with the given
// validate tag so a rule can be exercised in isolation.
func one(tag string, val any) any {
	f := reflect.StructField{
		Name: "V",
		Type: reflect.TypeOf(val),
		Tag:  reflect.StructTag(`json:"v" validate:"` + tag + `"`),
	}
	p := reflect.New(reflect.StructOf([]reflect.StructField{f}))
	p.Elem().Field(0).Set(reflect.ValueOf(val))
	return p.Interface()
}

// expect validates in and asserts that the resulting violations match want in
// order and conform to reasonRE. An empty want requires a nil error.
func expect(t *testing.T, v *Validator, in any, want ...viol) {
	t.Helper()
	err := v.Validate(in)
	if len(want) == 0 {
		if err != nil {
			t.Fatalf("Validate() = %v, want nil", err)
		}
		return
	}
	if !errors.Is(err, ErrValidationFailed) {
		t.Fatalf("Validate() = %v, want ErrValidationFailed", err)
	}
	var got []viol
	for _, fv := range violations(t, err) {
		if !reasonRE.MatchString(fv.Reason) {
			t.Errorf("reason %q (field %q) is not UPPER_SNAKE_CASE", fv.Reason, fv.Field)
		}
		got = append(got, viol{fv.Field, fv.Reason, fv.Description})
	}
	if !slices.Equal(got, want) {
		t.Fatalf("violations\n got: %+v\nwant: %+v", got, want)
	}
}

// TestDefaultRules verifies the reason and message for each built-in rule and
// unmapped fallback tag.
func TestDefaultRules(t *testing.T) {
	v := New()

	cases := []struct {
		name string
		tag  string
		val  any
		want []viol // nil means valid
	}{
		{"required/empty", "required", "", []viol{{"v", "REQUIRED", "This field is required."}}},
		{"required/value", "required", "x", nil},
		{"required/nil pointer", "required", (*string)(nil), []viol{{"v", "REQUIRED", "This field is required."}}},
		{"required/pointer to empty counts as present", "required", ptr(""), nil},

		{"notblank/spaces", "notblank", "  \t\n", []viol{{"v", "WHITESPACE_ONLY", "Cannot consist entirely of whitespace."}}},
		{"notblank/text", "notblank", " x ", nil},

		{"email/invalid", "email", "not-an-email", []viol{{"v", "EMAIL_INVALID", "Must be a valid email address."}}},
		{"email/ok", "email", "ada@example.com", nil},

		{"alphanum/space", "alphanum", "a b", []viol{{"v", "ALPHANUMERIC_INVALID", "Must contain only letters and numbers."}}},
		{"alphanum/ok", "alphanum", "abc123", nil},
		{"alphanum/is ASCII only", "alphanum", "héllo", []viol{{"v", "ALPHANUMERIC_INVALID", "Must contain only letters and numbers."}}},

		{"hex_color/invalid", "hex_color", "#fff", []viol{{"v", "HEX_COLOR_INVALID", "Must be a valid hex color (e.g., #FF5733)."}}},
		{"hex_color/ok", "hex_color", "#FF5733", nil},

		{"uuid/invalid", "uuid", "nope", []viol{{"v", "UUID_INVALID", "Must be a valid UUID."}}},
		{"uuid/ok", "uuid", "123e4567-e89b-12d3-a456-426614174000", nil},

		{"url/invalid", "url", "nope", []viol{{"v", "URL_INVALID", "Must be a valid URL."}}},
		{"url/accepts javascript:", "url", "javascript:alert(1)", nil},
		{"http_url/ftp", "http_url", "ftp://example.com", []viol{{"v", "URL_INVALID", "Must be a valid http or https URL."}}},
		{"http_url/ok", "http_url", "https://example.com", nil},

		{"oneof/bad", "oneof=red green blue", "pink", []viol{{"v", "CHOICE_INVALID", "Must be one of: red, green, blue."}}},
		{"oneof/ok", "oneof=red green blue", "red", nil},
		{"ne/equal", "ne=admin", "admin", []viol{{"v", "VALUE_INVALID", "Value cannot be admin."}}},
		{"ne/ok", "ne=admin", "ada", nil},

		{"unmapped tag/startswith", "startswith=ab", "zz", []viol{{"v", "VALUE_INVALID", "Invalid value."}}},
		{"unmapped tag/lowercase", "lowercase", "ABC", []viol{{"v", "VALUE_INVALID", "Invalid value."}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { expect(t, v, one(c.tag, c.val), c.want...) })
	}

	t.Run("eqfield does not leak the Go field name", func(t *testing.T) {
		type signup struct {
			Password string `json:"password"`
			Confirm  string `json:"confirmPassword" validate:"eqfield=Password"`
		}
		expect(t, v, &signup{Password: "a", Confirm: "b"},
			viol{"confirmPassword", "FIELD_MISMATCH", "Must match the related field."})
		expect(t, v, &signup{Password: "a", Confirm: "a"})
	})
}

// TestAliases verifies that built-in and user-defined aliases report the
// specific underlying rule that failed.
func TestAliases(t *testing.T) {
	v := New()
	longEmail := strings.Repeat("a", 250) + "@example.com"
	badURL := viol{"v", "URL_INVALID", "Must be a valid http or https URL."}

	t.Run("email_spec", func(t *testing.T) {
		cases := []struct {
			name string
			val  string
			want []viol
		}{
			{"ok", "ada@example.com", nil},
			{"not an email", "not-an-email", []viol{{"v", "EMAIL_INVALID", "Must be a valid email address."}}},
			{"empty is invalid without omitempty", "", []viol{{"v", "EMAIL_INVALID", "Must be a valid email address."}}},
			{"too short", "a@b.c", []viol{{"v", "MIN_LENGTH", "Must be at least 6 characters."}}},
			{"too long", longEmail, []viol{{"v", "MAX_LENGTH", "Cannot be longer than 255 characters."}}},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) { expect(t, v, one("email_spec", c.val), c.want...) })
		}
	})

	t.Run("token", func(t *testing.T) {
		expect(t, v, one("token", strings.Repeat("x", 1024)))
		expect(t, v, one("token", strings.Repeat("x", 1025)),
			viol{"v", "MAX_LENGTH", "Cannot be longer than 1024 characters."})
	})

	t.Run("url_spec", func(t *testing.T) {
		for _, in := range []string{
			"https://example.com", "http://example.com/a?b=c#d", "HTTPS://EXAMPLE.COM", "https://sub.example.com:8443/p",
		} {
			t.Run(fmt.Sprintf("valid/%s", in), func(t *testing.T) { expect(t, v, one("url_spec", in)) })
		}
		for _, in := range []string{
			"javascript:alert(1)", "JAVASCRIPT:alert(1)", "ftp://example.com", "data:text/html,hi",
			"file:///etc/passwd", "//example.com", "example.com", "https://", "mailto:a@b.c", "",
		} {
			t.Run(fmt.Sprintf("invalid/%s", in), func(t *testing.T) { expect(t, v, one("url_spec", in), badURL) })
		}
		t.Run("too long", func(t *testing.T) {
			expect(t, v, one("url_spec", "https://example.com/"+strings.Repeat("a", 2100)),
				viol{"v", "MAX_LENGTH", "Cannot be longer than 2048 characters."})
		})
	})

	t.Run("user-defined alias", func(t *testing.T) {
		v := New(WithAlias("user_password", "min=12,max=255"))
		expect(t, v, one("user_password", "short"),
			viol{"v", "MIN_LENGTH", "Must be at least 12 characters."})
		expect(t, v, one("user_password", "long-enough-password"))
	})
}

// TestRangeRules verifies that min/max/gte/lte adapt their reason suffix and
// wording to numeric, string (rune), and collection kinds.
func TestRangeRules(t *testing.T) {
	v := New()

	cases := []struct {
		name string
		tag  string
		val  any
		want []viol
	}{
		{"min/int", "min=1", 0, []viol{{"v", "MIN_VALUE", "Must be 1 or greater."}}},
		{"min/int pointer", "min=1", ptr(0), []viol{{"v", "MIN_VALUE", "Must be 1 or greater."}}},
		{"min/uint8", "min=1", uint8(0), []viol{{"v", "MIN_VALUE", "Must be 1 or greater."}}},
		{"max/float", "max=1.5", 2.0, []viol{{"v", "MAX_VALUE", "Must be 1.5 or less."}}},
		{"max/int ok", "max=5", 5, nil},

		{"min/string", "min=2", "a", []viol{{"v", "MIN_LENGTH", "Must be at least 2 characters."}}},
		{"max/string", "max=3", "abcd", []viol{{"v", "MAX_LENGTH", "Cannot be longer than 3 characters."}}},
		{"max/counts runes not bytes (fail)", "max=2", "日本語", []viol{{"v", "MAX_LENGTH", "Cannot be longer than 2 characters."}}},
		{"max/counts runes not bytes (pass)", "max=3", "日本語", nil},

		{"min/slice", "min=2", []string{"a"}, []viol{{"v", "MIN_ITEMS", "Must contain at least 2 items."}}},
		{"min/nil slice", "min=1", []string(nil), []viol{{"v", "MIN_ITEMS", "Must contain at least 1 items."}}},
		{"max/map", "max=1", map[string]int{"a": 1, "b": 2}, []viol{{"v", "MAX_ITEMS", "Cannot contain more than 1 items."}}},
		{"min/array", "min=3", [2]int{}, []viol{{"v", "MIN_ITEMS", "Must contain at least 3 items."}}},

		{"gte behaves like min", "gte=2", "a", []viol{{"v", "MIN_LENGTH", "Must be at least 2 characters."}}},
		{"lte behaves like max", "lte=1", 5, []viol{{"v", "MAX_VALUE", "Must be 1 or less."}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { expect(t, v, one(c.tag, c.val), c.want...) })
	}
}

// TestStrictRules verifies boundary inputs and non-string type guards for
// hex_color and notblank.
func TestStrictRules(t *testing.T) {
	v := New()

	t.Run("hex_color", func(t *testing.T) {
		bad := viol{"v", "HEX_COLOR_INVALID", "Must be a valid hex color (e.g., #FF5733)."}
		for _, in := range []string{"#FF5733", "#ff5733", "#aBc123", "#000000"} {
			t.Run(fmt.Sprintf("valid/%q", in), func(t *testing.T) { expect(t, v, one("hex_color", in)) })
		}
		for _, in := range []string{"", "#fff", "FF5733", "#GG5733", "#FF57331", "#FF573", "#FF5733\n", " #FF5733"} {
			t.Run(fmt.Sprintf("invalid/%q", in), func(t *testing.T) { expect(t, v, one("hex_color", in), bad) })
		}
		t.Run("non-string field fails instead of panicking", func(t *testing.T) { expect(t, v, one("hex_color", 123), bad) })
	})

	t.Run("notblank", func(t *testing.T) {
		bad := viol{"v", "WHITESPACE_ONLY", "Cannot consist entirely of whitespace."}
		for _, in := range []string{"", " ", "   ", "\t\n", "\u00a0\u2003"} {
			t.Run(fmt.Sprintf("blank/%q", in), func(t *testing.T) { expect(t, v, one("notblank", in), bad) })
		}
		for _, in := range []string{"x", " x ", "\u200b"} { // zero-width space is not whitespace
			t.Run(fmt.Sprintf("not blank/%q", in), func(t *testing.T) { expect(t, v, one("notblank", in)) })
		}
		t.Run("non-string field fails instead of panicking", func(t *testing.T) { expect(t, v, one("notblank", 123), bad) })
	})
}
