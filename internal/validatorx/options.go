package validatorx

import (
	"reflect"
	"strings"

	"github.com/go-playground/validator/v10"
)

// Option configures a Validator during construction. Options run after the
// defaults, so they may override them. New panics if an option is invalid.
type Option func(*Validator)

// WithAlias registers a tag alias (e.g. "user_password" for "min=12,max=255").
func WithAlias(alias, tags string) Option {
	return func(v *Validator) { v.validate.RegisterAlias(alias, tags) }
}

// WithAliases registers several tag aliases at once.
func WithAliases(aliases map[string]string) Option {
	return func(v *Validator) {
		for alias, tags := range aliases {
			v.validate.RegisterAlias(alias, tags)
		}
	}
}

// WithValidation registers a custom validation function and how its failures
// are reported. A nil Describer falls back to the generic message.
func WithValidation(tag string, fn validator.Func, d Describer) Option {
	return func(v *Validator) {
		v.mustRegister(tag, fn)
		if d != nil {
			v.describers[tag] = d
		}
	}
}

// WithDescriber sets how failures of an existing tag are reported. A nil
// Describer falls back to the generic message.
func WithDescriber(tag string, d Describer) Option {
	return func(v *Validator) { v.describers[tag] = d }
}

// WithTagNameFunc replaces the struct-tag-to-field-name extractor.
func WithTagNameFunc(fn validator.TagNameFunc) Option {
	return func(v *Validator) { v.validate.RegisterTagNameFunc(fn) }
}

// TagNames returns a TagNameFunc that uses the first non-empty, non-"-" name
// found in the given struct tags, checked in order. Fields with no usable
// name keep their Go name.
func TagNames(keys ...string) validator.TagNameFunc {
	return func(fld reflect.StructField) string {
		for _, key := range keys {
			name, _, _ := strings.Cut(fld.Tag.Get(key), ",")
			if name != "" && name != "-" {
				return name
			}
		}
		return fld.Name
	}
}
