package validatorx

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/go-playground/validator/v10"
)

// mustPanic runs fn and fails the test if it does not panic.
func mustPanic(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	fn()
}

// TestValidate_Concurrent verifies that a shared Validator is safe for
// concurrent use and does not mutate ErrValidationFailed. Run with -race.
func TestValidate_Concurrent(t *testing.T) {
	v := New()
	color := "#FF5733"

	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()

			// Exercise both valid and invalid inputs to stress cached validators.
			for range 200 {
				ok := &profileRequest{
					DisplayName: "Ada",
					Email:       "ada@example.com",
					BannerColor: &color,
					Links:       []link{{URL: "https://example.com"}},
				}
				bad := &profileRequest{DisplayName: " ", Email: "x", Tags: []string{"a", "b", "c"}}

				if err := v.Validate(ok); err != nil {
					t.Errorf("valid request failed: %v", err)
					return
				}
				if err := v.Validate(bad); !errors.Is(err, ErrValidationFailed) {
					t.Errorf("invalid request returned %v, want ErrValidationFailed", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	if n := len(ErrValidationFailed.Details()); n != 0 {
		t.Errorf("sentinel was mutated: %d details", n)
	}
}

// TestOptions verifies alias, describer, tag-name, and custom validation
// options, including override order and constructor panics.
func TestOptions(t *testing.T) {
	t.Run("WithAliases registers several aliases", func(t *testing.T) {
		v := New(WithAliases(map[string]string{"a1": "min=2", "a2": "max=1"}))
		expect(t, v, one("a1", "x"), viol{"v", "MIN_LENGTH", "Must be at least 2 characters."})
		expect(t, v, one("a2", "xx"), viol{"v", "MAX_LENGTH", "Cannot be longer than 1 characters."})
	})

	t.Run("an alias overrides a default alias", func(t *testing.T) {
		expect(t, New(WithAlias("email_spec", "email")), one("email_spec", "a@b.c"))
	})

	t.Run("a later option overrides an earlier one", func(t *testing.T) {
		v := New(WithAlias("short_text", "min=2"), WithAlias("short_text", "min=5"))
		expect(t, v, one("short_text", "abc"), viol{"v", "MIN_LENGTH", "Must be at least 5 characters."})
	})

	t.Run("WithDescriber overrides a built-in", func(t *testing.T) {
		v := New(WithDescriber("required", Fixed("MISSING", "Please fill this in.")))
		expect(t, v, one("required", ""), viol{"v", "MISSING", "Please fill this in."})
	})

	t.Run("a nil describer falls back to the generic message", func(t *testing.T) {
		v := New(WithDescriber("required", nil))
		expect(t, v, one("required", ""), viol{"v", "VALUE_INVALID", "Invalid value."})
	})

	t.Run("WithTagNameFunc replaces the field-name extractor", func(t *testing.T) {
		v := New(WithTagNameFunc(func(f reflect.StructField) string { return strings.ToLower(f.Name) }))
		expect(t, v, &struct {
			Foo string `json:"ignored" validate:"required"`
		}{}, viol{"foo", "REQUIRED", requiredMsg})
	})

	t.Run("WithValidation registers a rule and its describer", func(t *testing.T) {
		v := New(WithValidation("ok_only",
			func(fl validator.FieldLevel) bool { return fl.Field().String() == "ok" },
			Fixed("NOT_OK", "Must be ok.")))
		expect(t, v, one("ok_only", "bad"), viol{"v", "NOT_OK", "Must be ok."})
		expect(t, v, one("ok_only", "ok"))
	})

	t.Run("WithValidation without a describer uses the generic message", func(t *testing.T) {
		v := New(WithValidation("never", func(validator.FieldLevel) bool { return false }, nil))
		expect(t, v, one("never", "x"), viol{"v", "VALUE_INVALID", "Invalid value."})
	})

	t.Run("New panics on a restricted alias", func(t *testing.T) {
		mustPanic(t, func() { New(WithAlias("required", "min=1")) })
	})

	t.Run("New panics on an invalid validation registration", func(t *testing.T) {
		mustPanic(t, func() {
			New(WithValidation("", func(validator.FieldLevel) bool { return true }, nil))
		})
	})
}

// TestUndefinedTagPanicsAtFirstUse documents that unknown validate tags are
// caught lazily when a struct type is first validated.
func TestUndefinedTagPanicsAtFirstUse(t *testing.T) {
	v := New()
	mustPanic(t, func() {
		_ = v.Validate(&struct {
			X string `validate:"requird"`
		}{})
	})
}
