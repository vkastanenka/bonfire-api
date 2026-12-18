package validatorx

import (
	"errors"
	"maps"
	"testing"

	"bonfire-api/internal/errs"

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

func reasons(vs []errs.FieldViolation) map[string]string {
	m := make(map[string]string, len(vs))
	for _, v := range vs {
		m[v.Field] = v.Reason
	}
	return m
}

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

func TestValidate_GenericRootPath(t *testing.T) {
	vs := violations(t, New().Validate(&paged[int]{Item: 1}))
	if len(vs) != 1 || vs[0].Field != "limit" || vs[0].Reason != "MIN_VALUE" {
		t.Fatalf("violations = %+v", vs)
	}
}

func TestValidate_InvalidInput(t *testing.T) {
	for _, in := range []any{nil, "not a struct"} {
		if err := New().Validate(in); !errors.Is(err, ErrValidationExecutionFailed) {
			t.Errorf("Validate(%v) = %v, want ErrValidationExecutionFailed", in, err)
		}
	}
}

func TestWithValidation_CustomDescriber(t *testing.T) {
	v := New(WithValidation("ok_only",
		func(fl validator.FieldLevel) bool { return fl.Field().String() == "ok" },
		Fixed("NOT_OK", "Must be ok.")))

	type req struct {
		ID string `json:"id" validate:"ok_only"`
	}
	vs := violations(t, v.Validate(&req{ID: "bad"}))
	if len(vs) != 1 || vs[0].Reason != "NOT_OK" || vs[0].Description != "Must be ok." {
		t.Fatalf("violations = %+v", vs)
	}
}

func TestNew_PanicsOnInvalidRegistration(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	New(WithValidation("", func(validator.FieldLevel) bool { return true }, nil))
}
