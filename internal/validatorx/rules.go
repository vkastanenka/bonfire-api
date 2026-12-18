package validatorx

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"github.com/go-playground/validator/v10"
)

// Tags registered by default.
const (
	tagEmail    = "email_spec" // alias: email,min=6,max=255
	tagToken    = "token"      // alias: max=1024
	tagURL      = "url_spec"   // alias: http_url,max=2048
	tagHexColor = "hex_color"  // strict #RRGGBB; empty strings are rejected
	tagNotBlank = "notblank"   // non-empty after trimming whitespace
)

var hexColorRE = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// validateHexColor reports whether the field is a #RRGGBB string.
func validateHexColor(fl validator.FieldLevel) bool {
	f := fl.Field()
	return f.Kind() == reflect.String && hexColorRE.MatchString(f.String())
}

// validateNotBlank reports whether the field contains something other than whitespace.
func validateNotBlank(fl validator.FieldLevel) bool {
	f := fl.Field()
	return f.Kind() == reflect.String && strings.TrimSpace(f.String()) != ""
}

// Describer maps a failed validation to the AIP-193 field-violation reason
// and the client-facing message.
type Describer func(fe validator.FieldError) (reason, message string)

// Fixed returns a Describer that always reports the same reason and message.
func Fixed(reason, message string) Describer {
	return func(validator.FieldError) (string, string) { return reason, message }
}

// defaultDescribers returns the built-in tag descriptions, keyed by the
// underlying (alias-expanded) tag name reported by FieldError.ActualTag.
func defaultDescribers() map[string]Describer {
	minRule := rangeDescriber("MIN",
		"Must be at least %s characters.", "Must be %s or greater.", "Must contain at least %s items.")
	maxRule := rangeDescriber("MAX",
		"Cannot be longer than %s characters.", "Must be %s or less.", "Cannot contain more than %s items.")

	return map[string]Describer{
		"required":  Fixed("REQUIRED", "This field is required."),
		tagNotBlank: Fixed("WHITESPACE_ONLY", "Cannot consist entirely of whitespace."),
		"email":     Fixed("EMAIL_INVALID", "Must be a valid email address."),
		"alphanum":  Fixed("ALPHANUMERIC_INVALID", "Must contain only letters and numbers."),
		tagHexColor: Fixed("HEX_COLOR_INVALID", "Must be a valid hex color (e.g., #FF5733)."),
		"uuid":      Fixed("UUID_INVALID", "Must be a valid UUID."),
		"url":       Fixed("URL_INVALID", "Must be a valid URL."),
		"http_url":  Fixed("URL_INVALID", "Must be a valid http or https URL."),
		// Param is the Go field name, not the JSON name, so it is not echoed.
		"eqfield": Fixed("FIELD_MISMATCH", "Must match the related field."),
		"oneof":   describeOneOf,
		"ne":      describeNe,
		"min":     minRule,
		"gte":     minRule,
		"max":     maxRule,
		"lte":     maxRule,
	}
}

func describeOneOf(fe validator.FieldError) (string, string) {
	return "CHOICE_INVALID", fmt.Sprintf("Must be one of: %s.", strings.ReplaceAll(fe.Param(), " ", ", "))
}

func describeNe(fe validator.FieldError) (string, string) {
	return "VALUE_INVALID", fmt.Sprintf("Value cannot be %s.", fe.Param())
}

// rangeDescriber builds a Describer for min/max-style constraints whose
// wording depends on the kind of the validated field.
func rangeDescriber(prefix, stringMsg, numericMsg, collectionMsg string) Describer {
	return func(fe validator.FieldError) (string, string) {
		switch k := fe.Kind(); {
		case k == reflect.Slice || k == reflect.Map || k == reflect.Array:
			return prefix + "_ITEMS", fmt.Sprintf(collectionMsg, fe.Param())
		case k >= reflect.Int && k <= reflect.Float64: // every integer and float kind
			return prefix + "_VALUE", fmt.Sprintf(numericMsg, fe.Param())
		default:
			return prefix + "_LENGTH", fmt.Sprintf(stringMsg, fe.Param())
		}
	}
}
