package validatorx

import (
	"bonfire-api/internal/errs"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/go-playground/validator/v10"
)

type link struct {
	URL string `json:"url" validate:"url_spec"`
}

type profileRequest struct {
	DisplayName string   `json:"displayName" validate:"required,notblank,min=2,max=32"`
	Email       string   `json:"email" validate:"required,email_spec"`
	BannerColor *string  `json:"bannerColor,omitempty" validate:"omitempty,hex_color"`
	Tags        []string `json:"tags" validate:"max=2"`
	Links       []link   `json:"links" validate:"dive"`
}

type paged[T any] struct {
	Limit int `query:"limit" validate:"min=1"`
	Item  T   `json:"item"`
}

// violations extracts the BadRequest field violations from err or fails the test.
func violations(t *testing.T, err error) []errs.FieldViolation {
	t.Helper()
	e := errs.As(err)
	if e == nil {
		t.Fatalf("want *errs.Error, got %T: %v", err, err)
	}
	for _, d := range e.Details() {
		if br, ok := d.(errs.BadRequest); ok {
			return br.FieldViolations
		}
	}
	t.Fatal("no BadRequest detail")
	return nil
}

// reasons maps each field violation's field path to its reason code.
func reasons(vs []errs.FieldViolation) map[string]string {
	m := make(map[string]string, len(vs))
	for _, v := range vs {
		m[v.Field] = v.Reason
	}
	return m
}

// TestValidate_Valid verifies that a conforming struct passes validation.
func TestValidate_Valid(t *testing.T) {
	color := "#FF5733"
	err := New().Validate(&profileRequest{
		DisplayName: "Ada",
		Email:       "ada@example.com",
		BannerColor: &color,
		Links:       []link{{URL: "https://example.com"}},
	})
	if err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

// TestValidate_ReportsFieldViolations verifies that invalid fields produce
// ErrValidationFailed with the expected AIP-193 reasons and paths.
func TestValidate_ReportsFieldViolations(t *testing.T) {
	color := "#fff"
	err := New().Validate(&profileRequest{
		DisplayName: "   ",
		Email:       "nope",
		BannerColor: &color,
		Tags:        []string{"a", "b", "c"},
		Links:       []link{{URL: "https://ok.example"}, {URL: "javascript:alert(1)"}},
	})
	if !errors.Is(err, ErrValidationFailed) {
		t.Fatalf("err = %v, want ErrValidationFailed", err)
	}

	want := map[string]string{
		"displayName":  "WHITESPACE_ONLY",
		"email":        "EMAIL_INVALID",
		"bannerColor":  "HEX_COLOR_INVALID",
		"tags":         "MAX_ITEMS",
		"links[1].url": "URL_INVALID",
	}
	if got := reasons(violations(t, err)); !maps.Equal(got, want) {
		t.Errorf("violations = %v, want %v", got, want)
	}
}

// TestValidate_InvalidInput verifies that non-struct or nil inputs return
// ErrValidationExecutionFailed with the underlying cause preserved.
func TestValidate_InvalidInput(t *testing.T) {
	v := New()
	for name, in := range map[string]any{
		"nil":                nil,
		"string":             "not a struct",
		"int":                42,
		"nil struct pointer": (*profileRequest)(nil),
		"time.Time":          time.Now(),
	} {
		t.Run(name, func(t *testing.T) {
			err := v.Validate(in)
			if !errors.Is(err, ErrValidationExecutionFailed) {
				t.Fatalf("Validate(%v) = %v, want ErrValidationExecutionFailed", in, err)
			}
			if errors.Is(err, ErrValidationFailed) {
				t.Error("misuse must not look like a client error")
			}
			var ive *validator.InvalidValidationError
			if !errors.As(err, &ive) {
				t.Errorf("cause not preserved: %v", err)
			}
		})
	}
}
