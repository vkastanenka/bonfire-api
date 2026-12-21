package parse

import (
	"slices"
	"strconv"

	"bonfire-api/internal/sanitize"
)

// EnumInt validates integer inputs against enum upper bounds (0 < raw < max).
func EnumInt[T ~int](raw int, max T, fieldName string) (T, error) {
	val := T(raw)
	if raw <= 0 || val >= max {
		return 0, ErrValueInvalid(fieldName, strconv.Itoa(raw))
	}
	return val, nil
}

// EnumString parses input into the enum value named in names.
// Index 0 is reserved for the unknown value and is never accepted.
func EnumString[T ~int](input string, names []string, fieldName string) (T, error) {
	cleaned := sanitize.Enum(input)
	if cleaned == "" {
		return 0, ErrFieldRequired(fieldName, input)
	}

	if i := slices.Index(names, cleaned); i > 0 {
		return T(i), nil
	}
	return 0, ErrValueInvalid(fieldName, input)
}
