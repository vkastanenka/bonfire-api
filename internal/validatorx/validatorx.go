// Package validatorx wraps go-playground/validator and reports failures as
// *errs.Error values carrying an errs.BadRequest detail.
package validatorx

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"bonfire-api/internal/errs"

	"github.com/go-playground/validator/v10"
)

// Validator validates structs and translates failures into AIP-193 errors.
// It is safe for concurrent use; all configuration happens in New.
type Validator struct {
	validate   *validator.Validate
	describers map[string]Describer
}

// New returns a Validator configured with default rules and any options. It
// panics on invalid rule or alias registrations, treating static
// misconfiguration like regexp.MustCompile.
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

// Validate validates s (a struct or pointer to struct). Constraint failures
// return ErrValidationFailed with an errs.BadRequest detail; invalid inputs
// return ErrValidationExecutionFailed.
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

	// Strip the root type prefix so field paths match client payloads.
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
	if d := v.describers[fe.ActualTag()]; d != nil {
		return d(fe)
	}
	return "VALUE_INVALID", "Invalid value."
}

// applyDefaults registers standard tag-name resolution, aliases, and rules.
func (v *Validator) applyDefaults() {
	v.validate.RegisterTagNameFunc(TagNames("json", "query", "path"))

	v.validate.RegisterAlias(tagEmail, "email,min=6,max=255")
	v.validate.RegisterAlias(tagToken, "max=1024")
	v.validate.RegisterAlias(tagURL, "http_url,max=2048")

	v.mustRegister(tagHexColor, validateHexColor)
	v.mustRegister(tagNotBlank, validateNotBlank)
}

// mustRegister registers a custom validation tag or panics on error.
func (v *Validator) mustRegister(tag string, fn validator.Func) {
	if err := v.validate.RegisterValidation(tag, fn); err != nil {
		panic(fmt.Sprintf("validatorx: register validation %q: %v", tag, err))
	}
}

// namespacePrefix returns the root type name followed by '.', or "" for
// anonymous structs.
func namespacePrefix(s any) string {
	if name := reflect.Indirect(reflect.ValueOf(s)).Type().Name(); name != "" {
		return name + "."
	}
	return ""
}
