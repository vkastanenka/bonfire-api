// Package validatorx wraps go-playground/validator and reports failures as
// *errs.Error values carrying an errs.BadRequest detail.
package validatorx

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"bonfire-api/internal/errs"

	"github.com/go-playground/validator/v10"
)

var nonReasonChars = regexp.MustCompile(`[^A-Z0-9]+`)

// Validator validates structs and translates failures into AIP-193 errors.
// It is safe for concurrent use; all configuration happens in New.
type Validator struct {
	validate   *validator.Validate
	describers map[string]Describer
}

// New returns a Validator with the default rules plus any options. It panics
// if a rule or alias cannot be registered: that is static misconfiguration
// and should fail at startup, like regexp.MustCompile.
func New(opts ...Option) *Validator {
	v := &Validator{
		validate:   validator.New(validator.WithRequiredStructEnabled()),
		describers: defaultDescribers(),
	}
	v.applyDefaults()

	for _, opt := range opts {
		opt(v)
	}
	return v
}

// Validate validates s (a struct or pointer to struct). On constraint
// violations it returns ErrValidationFailed with one errs.BadRequest detail
// listing every field violation.
func (v *Validator) Validate(s any) error {
	err := v.validate.Struct(s)
	if err == nil {
		return nil
	}

	var verrs validator.ValidationErrors
	if !errors.As(err, &verrs) {
		// Struct only returns *InvalidValidationError otherwise (bad input to Validate).
		return ErrValidationExecutionFailed.WithCause(err)
	}

	prefix := namespacePrefix(s)
	violations := make([]errs.FieldViolation, len(verrs))
	for i, fe := range verrs {
		reason, message := v.describe(fe)
		violations[i] = errs.NewFieldViolation(strings.TrimPrefix(fe.Namespace(), prefix), message, reason)
	}

	return ErrValidationFailed.With(errs.Config{
		Details: []errs.Detail{errs.NewBadRequest(violations...)},
		Cause:   err,
	})
}

// describe returns the reason and message for a failed field.
func (v *Validator) describe(fe validator.FieldError) (reason, message string) {
	if d, ok := v.describers[fe.ActualTag()]; ok {
		return d(fe)
	}
	return fallbackReason(fe.ActualTag()), "Invalid value."
}

func (v *Validator) applyDefaults() {
	v.validate.RegisterTagNameFunc(fieldName)

	v.validate.RegisterAlias(tagEmail, "email,min=6,max=255")
	v.validate.RegisterAlias(tagToken, "max=1024")
	v.validate.RegisterAlias(tagURL, "http_url,max=2048")

	v.mustRegister(tagHexColor, validateHexColor)
	v.mustRegister(tagNotBlank, validateNotBlank)
}

func (v *Validator) mustRegister(tag string, fn validator.Func) {
	if err := v.validate.RegisterValidation(tag, fn); err != nil {
		panic(fmt.Sprintf("validatorx: register validation %q: %v", tag, err))
	}
}

// fieldName returns the client-facing name of a struct field: the first
// non-empty, non-"-" name among its json, query, and path tags.
func fieldName(fld reflect.StructField) string {
	for _, key := range [...]string{"json", "query", "path"} {
		name, _, _ := strings.Cut(fld.Tag.Get(key), ",")
		if name != "" && name != "-" {
			return name
		}
	}
	return fld.Name
}

// namespacePrefix returns the prefix validator puts on every namespace: the
// root type's name plus a dot, or "" for anonymous structs.
func namespacePrefix(s any) string {
	t := reflect.TypeOf(s)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Name() == "" {
		return ""
	}
	return t.Name() + "."
}

// fallbackReason derives a well-formed UPPER_SNAKE_CASE reason from a tag that
// has no Describer. ActualTag can be an OR group such as "eq=|hex_color".
func fallbackReason(tag string) string {
	r := strings.Trim(nonReasonChars.ReplaceAllString(strings.ToUpper(tag), "_"), "_")
	switch {
	case r == "":
		return "VALUE_INVALID"
	case r[0] >= '0' && r[0] <= '9':
		r = "TAG_" + r
	}
	return r + "_INVALID"
}
