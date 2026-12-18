package validatorx

import (
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"bonfire-api/internal/errs"

	"github.com/go-playground/validator/v10"
)

// reasonRE is the AIP-193 reason shape: upper snake case, no empty segments.
var reasonRE = regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*$`)

type viol struct{ Field, Reason, Message string }

func ptr[T any](v T) *T { return &v }

// one builds a pointer to an anonymous single-field struct whose field "v"
// carries the given validate tag, so each rule can be exercised in isolation.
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

func collect(t *testing.T, err error) []viol {
	t.Helper()
	var out []viol
	for _, fv := range violations(t, err) {
		if !reasonRE.MatchString(fv.Reason) {
			t.Errorf("reason %q (field %q) is not UPPER_SNAKE_CASE", fv.Reason, fv.Field)
		}
		out = append(out, viol{fv.Field, fv.Reason, fv.Description})
	}
	return out
}

func expect(t *testing.T, v *Validator, in any, want ...viol) {
	t.Helper()
	err := v.Validate(in)
	if len(want) == 0 {
		if err != nil {
			t.Fatalf("Validate() = %v, want nil", err)
		}
		return
	}
	if err == nil {
		t.Fatalf("Validate() = nil, want %+v", want)
	}
	if got := collect(t, err); !slices.Equal(got, want) {
		t.Fatalf("violations\n got: %+v\nwant: %+v", got, want)
	}
}

func TestRules(t *testing.T) {
	v := New()
	longEmail := strings.Repeat("a", 64) + "@" + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 63) + ".com"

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
		{"notblank/unicode spaces", "notblank", "\u00a0\u2003", []viol{{"v", "WHITESPACE_ONLY", "Cannot consist entirely of whitespace."}}},
		{"notblank/text", "notblank", " x ", nil},
		{"notblank/zero-width space is NOT whitespace", "notblank", "\u200b", nil},

		{"email_spec/ok", "email_spec", "ada@example.com", nil},
		{"email_spec/invalid", "email_spec", "not-an-email", []viol{{"v", "EMAIL_INVALID", "Must be a valid email address."}}},
		{"email_spec/empty is invalid without omitempty", "email_spec", "", []viol{{"v", "EMAIL_INVALID", "Must be a valid email address."}}},
		{"email_spec/too short", "email_spec", "a@b.c", []viol{{"v", "MIN_LENGTH", "Must be at least 6 characters."}}},
		{"email_spec/too long", "email_spec", longEmail, []viol{{"v", "MAX_LENGTH", "Cannot be longer than 255 characters."}}},

		{"alphanum/ok", "alphanum", "abc123", nil},
		{"alphanum/space", "alphanum", "a b", []viol{{"v", "ALPHANUMERIC_INVALID", "Must contain only letters and numbers."}}},
		{"alphanum/is ASCII only", "alphanum", "héllo", []viol{{"v", "ALPHANUMERIC_INVALID", "Must contain only letters and numbers."}}},

		{"uuid/ok", "uuid", "123e4567-e89b-12d3-a456-426614174000", nil},
		{"uuid/invalid", "uuid", "nope", []viol{{"v", "UUID_INVALID", "Must be a valid UUID."}}},

		{"url/plain url accepts javascript:", "url", "javascript:alert(1)", nil},
		{"url/invalid", "url", "nope", []viol{{"v", "URL_INVALID", "Must be a valid URL."}}},
		{"token/too long", "token", strings.Repeat("x", 1025), []viol{{"v", "MAX_LENGTH", "Cannot be longer than 1024 characters."}}},
		{"token/ok", "token", strings.Repeat("x", 1024), nil},

		{"min/int", "min=1", 0, []viol{{"v", "MIN_VALUE", "Must be 1 or greater."}}},
		{"min/int pointer", "min=1", ptr(0), []viol{{"v", "MIN_VALUE", "Must be 1 or greater."}}},
		{"min/uint8", "min=1", uint8(0), []viol{{"v", "MIN_VALUE", "Must be 1 or greater."}}},
		{"max/float", "max=1.5", 2.0, []viol{{"v", "MAX_VALUE", "Must be 1.5 or less."}}},
		{"min/string", "min=2", "a", []viol{{"v", "MIN_LENGTH", "Must be at least 2 characters."}}},
		{"max/string", "max=3", "abcd", []viol{{"v", "MAX_LENGTH", "Cannot be longer than 3 characters."}}},
		{"max/counts runes not bytes (fail)", "max=2", "日本語", []viol{{"v", "MAX_LENGTH", "Cannot be longer than 2 characters."}}},
		{"max/counts runes not bytes (pass)", "max=3", "日本語", nil},
		{"min/slice", "min=2", []string{"a"}, []viol{{"v", "MIN_ITEMS", "Must contain at least 2 items."}}},
		{"min/nil slice", "min=1", []string(nil), []viol{{"v", "MIN_ITEMS", "Must contain at least 1 items."}}},
		{"max/map", "max=1", map[string]int{"a": 1, "b": 2}, []viol{{"v", "MAX_ITEMS", "Cannot contain more than 1 items."}}},
		{"min/array", "min=3", [2]int{}, []viol{{"v", "MIN_ITEMS", "Must contain at least 3 items."}}},
		{"gte maps like min", "gte=2", "a", []viol{{"v", "MIN_LENGTH", "Must be at least 2 characters."}}},
		{"lte maps like max", "lte=1", 5, []viol{{"v", "MAX_VALUE", "Must be 1 or less."}}},

		{"oneof/bad", "oneof=red green blue", "pink", []viol{{"v", "CHOICE_INVALID", "Must be one of: red, green, blue."}}},
		{"oneof/ok", "oneof=red green blue", "red", nil},
		{"ne", "ne=admin", "admin", []viol{{"v", "VALUE_INVALID", "Value cannot be admin."}}},

		{"unmapped tag falls back", "startswith=ab", "zz", []viol{{"v", "STARTSWITH_INVALID", "Invalid value."}}},
		{"unmapped tag falls back/2", "lowercase", "ABC", []viol{{"v", "LOWERCASE_INVALID", "Invalid value."}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { expect(t, v, one(c.tag, c.val), c.want...) })
	}
}

func TestHexColor(t *testing.T) {
	v := New()
	bad := viol{"v", "HEX_COLOR_INVALID", "Must be a valid hex color (e.g., #FF5733)."}
	for in, valid := range map[string]bool{
		"#FF5733": true, "#ff5733": true, "#aBc123": true, "#000000": true,
		"": false, "#fff": false, "FF5733": false, "#GG5733": false,
		"#FF57331": false, "#FF5733\n": false, " #FF5733": false, "#FF573": false,
	} {
		t.Run(in, func(t *testing.T) {
			if valid {
				expect(t, v, one("hex_color", in))
			} else {
				expect(t, v, one("hex_color", in), bad)
			}
		})
	}
}

func TestHTTPURL(t *testing.T) {
	v := New()
	bad := viol{"v", "URL_INVALID", "Must be a valid http or https URL."}
	for _, in := range []string{"https://example.com", "http://example.com/a?b=c#d", "HTTPS://EXAMPLE.COM", "https://sub.example.com:8443/p"} {
		t.Run("valid/"+in, func(t *testing.T) { expect(t, v, one("url_spec", in)) })
	}
	for _, in := range []string{
		"javascript:alert(1)", "JAVASCRIPT:alert(1)", "ftp://example.com", "data:text/html,hi",
		"file:///etc/passwd", "//example.com", "example.com", "https://", "mailto:a@b.c", "",
	} {
		t.Run("invalid/"+in, func(t *testing.T) { expect(t, v, one("url_spec", in), bad) })
	}
	t.Run("too long", func(t *testing.T) {
		expect(t, v, one("url_spec", "https://example.com/"+strings.Repeat("a", 2100)),
			viol{"v", "MAX_LENGTH", "Cannot be longer than 2048 characters."})
	})
}

func TestOrGroupReasonIsWellFormed(t *testing.T) {
	expect(t, New(), one("omitempty,eq=|hex_color", ptr("#fff")), viol{"v", "EQ_HEX_COLOR_INVALID", "Invalid value."})
}

func TestFallbackReason(t *testing.T) {
	for in, want := range map[string]string{
		"startswith": "STARTSWITH_INVALID", "eq=|hex_color": "EQ_HEX_COLOR_INVALID",
		"iso3166_1_alpha2": "ISO3166_1_ALPHA2_INVALID", "9lives": "TAG_9LIVES_INVALID",
		"": "VALUE_INVALID", "||": "VALUE_INVALID", "a--b": "A_B_INVALID",
	} {
		if got := fallbackReason(in); got != want || !reasonRE.MatchString(got) {
			t.Errorf("fallbackReason(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPointerOmitEmptySemantics(t *testing.T) {
	v := New()
	t.Run("nil pointer is skipped", func(t *testing.T) { expect(t, v, one("omitempty,hex_color", (*string)(nil))) })
	t.Run("pointer to empty string is still validated", func(t *testing.T) {
		expect(t, v, one("omitempty,hex_color", ptr("")), viol{"v", "HEX_COLOR_INVALID", "Must be a valid hex color (e.g., #FF5733)."})
	})
}

func TestEqFieldMessageDoesNotLeakGoFieldName(t *testing.T) {
	type signup struct {
		Password        string `json:"password"`
		ConfirmPassword string `json:"confirmPassword" validate:"eqfield=Password"`
	}
	vs := collect(t, New().Validate(&signup{Password: "a", ConfirmPassword: "b"}))
	if len(vs) != 1 || vs[0].Field != "confirmPassword" || vs[0].Reason != "FIELD_MISMATCH" || strings.Contains(vs[0].Message, "Password") {
		t.Fatalf("violations = %+v", vs)
	}
}

func TestFieldNames(t *testing.T) {
	type names struct {
		A string `json:"a_json" validate:"required"`
		B string `query:"b_q" validate:"required"`
		C string `path:"c_p" validate:"required"`
		D string `json:",omitempty" query:"d_q" validate:"required"`
		E string `json:"-" validate:"required"`
		F string `validate:"required"`
		G string `json:"g_json" query:"g_q" validate:"required"`
	}
	req := "This field is required."
	expect(t, New(), &names{},
		viol{"a_json", "REQUIRED", req}, viol{"b_q", "REQUIRED", req}, viol{"c_p", "REQUIRED", req},
		viol{"d_q", "REQUIRED", req}, viol{"E", "REQUIRED", req}, viol{"F", "REQUIRED", req}, viol{"g_json", "REQUIRED", req})
}

func TestNestedPaths(t *testing.T) {
	type inner struct {
		Name string `json:"name" validate:"required"`
	}
	type outer struct {
		Profile inner            `json:"profile"`
		Ptr     *inner           `json:"ptr"`
		Items   []*inner         `json:"items" validate:"dive"`
		ByKey   map[string]inner `json:"byKey" validate:"dive"`
	}
	req := "This field is required."
	in := outer{
		Ptr:   &inner{},
		Items: []*inner{{Name: "ok"}, {}},
		ByKey: map[string]inner{"k": {}},
	}
	for name, root := range map[string]any{"pointer root": &in, "value root": in} {
		t.Run(name, func(t *testing.T) {
			expect(t, New(), root,
				viol{"profile.name", "REQUIRED", req}, viol{"ptr.name", "REQUIRED", req},
				viol{"items[1].name", "REQUIRED", req}, viol{"byKey[k].name", "REQUIRED", req})
		})
	}
}

func TestAnonymousRootStructHasCleanPaths(t *testing.T) {
	expect(t, New(), &struct {
		A string `json:"a" validate:"required"`
	}{}, viol{"a", "REQUIRED", "This field is required."})
}

func TestRequiredAppliesToNonPointerStructs(t *testing.T) {
	type cfg struct{ X string }
	expect(t, New(), &struct {
		Cfg cfg `json:"cfg" validate:"required"`
	}{}, viol{"cfg", "REQUIRED", "This field is required."})
}

func TestEmbeddedStructPathIsKnownLimitation(t *testing.T) {
	type Base struct {
		ID string `json:"id" validate:"required"`
	}
	type req struct {
		Base
	}
	vs := collect(t, New().Validate(&req{}))
	t.Logf("embedded struct path = %q (encoding/json would flatten this to %q)", vs[0].Field, "id")
}

func TestOptions(t *testing.T) {
	t.Run("alias expands and reports underlying rule", func(t *testing.T) {
		v := New(WithAlias("user_password", "min=12,max=255"))
		expect(t, v, one("user_password", "short"), viol{"v", "MIN_LENGTH", "Must be at least 12 characters."})
	})
	t.Run("aliases map", func(t *testing.T) {
		v := New(WithAliases(map[string]string{"a1": "min=2", "a2": "max=1"}))
		expect(t, v, one("a1", "x"), viol{"v", "MIN_LENGTH", "Must be at least 2 characters."})
		expect(t, v, one("a2", "xx"), viol{"v", "MAX_LENGTH", "Cannot be longer than 1 characters."})
	})
	t.Run("later options override defaults", func(t *testing.T) {
		expect(t, New(WithAlias("email_spec", "email")), one("email_spec", "a@b.c"))
	})
	t.Run("describer overrides builtin", func(t *testing.T) {
		v := New(WithDescriber("required", Fixed("MISSING", "Please fill this in.")))
		expect(t, v, one("required", ""), viol{"v", "MISSING", "Please fill this in."})
	})
	t.Run("custom tag name func", func(t *testing.T) {
		v := New(WithTagNameFunc(func(f reflect.StructField) string { return strings.ToLower(f.Name) }))
		expect(t, v, &struct {
			Foo string `json:"ignored" validate:"required"`
		}{}, viol{"foo", "REQUIRED", "This field is required."})
	})
	t.Run("custom validation without describer uses fallback", func(t *testing.T) {
		v := New(WithValidation("never", func(validator.FieldLevel) bool { return false }, nil))
		expect(t, v, one("never", "x"), viol{"v", "NEVER_INVALID", "Invalid value."})
	})
	t.Run("alias registration panics on restricted tag", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic")
			}
		}()
		New(WithAlias("required", "min=1"))
	})
}

func TestErrorShape(t *testing.T) {
	v := New()
	type req struct {
		A string `json:"a" validate:"required"`
		B string `json:"b" validate:"required"`
	}
	err1 := v.Validate(&req{})
	err2 := v.Validate(&req{A: "x"})

	if err1 == ErrValidationFailed || err2 == ErrValidationFailed {
		t.Fatal("must return a copy, never the shared sentinel")
	}
	if n := len(ErrValidationFailed.Details()); n != 0 {
		t.Fatalf("sentinel was mutated: %d details", n)
	}
	if n := len(collect(t, err1)); n != 2 {
		t.Errorf("first error has %d violations, want 2 (second call must not leak into it)", n)
	}
	if n := len(collect(t, err2)); n != 1 {
		t.Errorf("second error has %d violations, want 1", n)
	}
	if e := errs.As(err1); e.Code() != errs.CodeInvalidArgument {
		t.Errorf("code = %v, want INVALID_ARGUMENT", e.Code())
	}
	var verrs validator.ValidationErrors
	if !errors.As(err1, &verrs) || len(verrs) != 2 {
		t.Errorf("cause not preserved: %v", err1)
	}
	if !errors.Is(err1, ErrValidationFailed) || errors.Is(err1, ErrValidationExecutionFailed) {
		t.Error("errors.Is identity wrong")
	}
}

func TestUndefinedTagPanicsAtFirstUse(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic for undefined validation tag")
		}
	}()
	_ = New().Validate(&struct {
		X string `validate:"requird"`
	}{})
}

func TestConcurrentUse(t *testing.T) {
	v := New()
	var wg sync.WaitGroup
	for g := 0; g < 32; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				c := "#FF5733"
				ok := &profileRequest{DisplayName: "Ada", Email: "ada@example.com", BannerColor: &c}
				bad := &profileRequest{DisplayName: " ", Email: "x", Tags: []string{"a", "b", "c"}}
				if err := v.Validate(ok); err != nil {
					t.Errorf("valid request failed: %v", err)
					return
				}
				if err := v.Validate(bad); !errors.Is(err, ErrValidationFailed) {
					t.Errorf("invalid request: %v", err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

func FuzzValidate(f *testing.F) {
	for _, s := range []string{"", "x", "  ", "#FF5733", "https://a.b", "a@b.co", "javascript:alert(1)", "\u200b", "日本語", "\x00\xff", "#FF5733\n"} {
		f.Add(s)
	}
	v := New()
	type in struct {
		Name  string `json:"name" validate:"required,notblank,min=2,max=32"`
		Email string `json:"email" validate:"omitempty,email_spec"`
		Color string `json:"color" validate:"omitempty,hex_color"`
		URL   string `json:"url" validate:"omitempty,url_spec"`
		Tok   string `json:"tok" validate:"token"`
		Or    string `json:"or" validate:"eq=|hex_color"`
	}
	type color struct {
		C string `json:"c" validate:"hex_color"`
	}
	type blank struct {
		B string `json:"b" validate:"notblank"`
	}
	f.Fuzz(func(t *testing.T, s string) {
		if err := v.Validate(&in{Name: s, Email: s, Color: s, URL: s, Tok: s, Or: s}); err != nil {
			for _, fv := range violations(t, err) {
				if !reasonRE.MatchString(fv.Reason) || fv.Description == "" || fv.Field == "" {
					t.Fatalf("malformed violation for %q: %+v", s, fv)
				}
			}
		}
		isHex := len(s) == 7 && s[0] == '#' && strings.Trim(s[1:], "0123456789abcdefABCDEF") == ""
		if got := v.Validate(&color{s}) == nil; got != isHex {
			t.Fatalf("hex_color(%q) = %v, want %v", s, got, isHex)
		}
		if got := v.Validate(&blank{s}) == nil; got != (strings.TrimSpace(s) != "") {
			t.Fatalf("notblank(%q) = %v", s, got)
		}
	})
}

func BenchmarkValidate_Valid(b *testing.B) {
	v := New()
	c := "#FF5733"
	req := &profileRequest{DisplayName: "Ada", Email: "ada@example.com", BannerColor: &c, Links: []link{{URL: "https://example.com"}}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = v.Validate(req)
	}
}

func BenchmarkValidate_Invalid(b *testing.B) {
	v := New()
	req := &profileRequest{DisplayName: " ", Email: "x", Tags: []string{"a", "b", "c"}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = v.Validate(req)
	}
}
