# `internal/validatorx`

A thin wrapper around [go-playground/validator](https://github.com/go-playground/validator)
that turns struct-tag validation failures into a single AIP-193 error.
It is built for validating user input: request bodies, query strings, and path parameters.
Handlers call `Validate` and return the result.

- **Complete:** one call reports every invalid field, not just the first.
- **Client-shaped:** field paths use the names clients send (`json`, `query`, `path` tags), never the root type name.
- **Safe:** messages never echo submitted values, and a programmer error is kept apart from bad client input.

## Contents

1. [Why a wrapper](#why-a-wrapper)
2. [Usage](#usage)
3. [Guarantees](#guarantees)
4. [Built-in rules](#built-in-rules)
5. [How it works](#how-it-works)
6. [Options](#options)
7. [Design decisions](#design-decisions)
8. [Known limitations](#known-limitations)
9. [Testing](#testing)

---

## Why a wrapper

The API reports every client-facing error in the AIP-193 format, so an invalid
request has to become a structured error with a stable reason and per-field
details. This package converts validator errors into them, so every endpoint reports
invalid requests the same way and new rules are added in one place.

## Usage

```go
type UpdateEmailRequest struct {
    Password string `json:"password" validate:"required,user_password"`
    NewEmail string `json:"newEmail" validate:"required,email_spec"`
}

v := validatorx.New(
    validatorx.WithAliases(user.ValidationAliases()), // user_password -> min=12,max=64
)

if err := v.Validate(&req); err != nil {
    return err // already an AIP-193 error
}
```

A failing request produces one error carrying every violation. The wire format
is owned by `errs` with the following shape:

```json
{
  "error": {
    "status": "INVALID_ARGUMENT",
    "message": "Validation failed.",
    "details": [
      {
        "fieldViolations": [
          {
            "field": "newEmail",
            "reason": "EMAIL_INVALID",
            "description": "Must be a valid email address."
          },
          {
            "field": "password",
            "reason": "MIN_LENGTH",
            "description": "Must be at least 12 characters."
          }
        ]
      }
    ]
  }
}
```

Things to know when writing request structs:

- Fields are named after their `json`, `query`, or `path` tag, in that priority order. A field with none of them is reported under its Go name.
- Slices and maps need `dive` for their elements to be checked: `validate:"dive"`.
- Create the `Validator` once at startup and share it. `New` panics on a bad option, so misconfiguration fails at boot.

---

## Guarantees

| #   | Guarantee                                                                                                                                                                                        |
| --- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| G1  | **Complete reporting.** Every failing field is reported in a single `ErrValidationFailed`. A valid struct, passed by value or by pointer, returns `nil`.                                         |
| G2  | **Client-facing paths.** Paths use the `json`, `query`, or `path` name, include nesting, slice indexes, and map keys (`links[1].url`), and never contain the root type name.                     |
| G3  | **Stable reasons.** Every default rule has a fixed `UPPER_SNAKE_CASE` reason and message. An alias reports the underlying rule that failed, and a tag with no describer reports `VALUE_INVALID`. |
| G4  | **No input echo.** Built-in messages and reasons never contain the submitted value.                                                                                                              |
| G5  | **Misuse is not a client error.** Validating `nil`, a non-struct, or a nil pointer returns `ErrValidationExecutionFailed` (internal), never a 400, with the original error kept as the cause.    |
| G6  | **Safe to share.** All configuration happens in `New`. Concurrent `Validate` calls are safe, and the package-level error sentinels are never mutated.                                            |

---

## How it works

**Construction.** `New` creates the library validator with required-struct
checking on, loads the default describers, registers the field-name function,
aliases, and custom rules, then applies caller options in order. After `New`
returns, the `Validator` is only read.

**Validation.** `Validate` calls the library once and branches on the result:

1. No error: return `nil`.
2. Anything other than field failures (bad input to `Validate`): return `ErrValidationExecutionFailed` with the cause.
3. Field failures: build one violation per failure and return `ErrValidationFailed` with a single `BadRequest` detail. The library error is kept as the cause for server-side logs.

**Field paths.** The library reports namespaces like
`UpdateEmailRequest.links[1].url`. `TagNames("json", "query", "path")` supplies
the client-facing name of each field (the first non-empty, non-`-` name wins),
and the root type name plus its dot is trimmed from the front.

**Describing a failure.** Each failure is looked up by its underlying tag
(`ActualTag`), so aliases need no describers of their own. A missing or nil
describer falls back to `VALUE_INVALID` and `Invalid value.`.

---

## Testing

All tests are plain unit tests: no Docker, no build tags. They are mostly
table-driven. A small helper, `one(tag, value)`, builds a single-field struct
with the given `validate` tag using `reflect.StructOf`, so each rule gets its
own table row without a throwaway struct.

### Test plan

Tests marked ✓ already exist in `validatorx_test.go`.

| Step | Test                                    | What it checks                                                                                                                                                                                                                                                          | Covers     |
| ---- | --------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------- |
| 1    | `TestValidate_Valid` ✓                  | A valid struct returns `nil`. Add a by-value case.                                                                                                                                                                                                                      | G1         |
| 2    | `TestValidate_ReportsFieldViolations` ✓ | Several invalid fields come back in one error, each with the right reason, including a nested slice path such as `links[1].url`.                                                                                                                                        | G1, G2, G3 |
| 3    | `TestDefaultRules`                      | One failing input per default rule: exact reason and message. Every reason matches `^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*$`. `eqfield` does not leak the Go field name. An unmapped tag (`lowercase`) gives `VALUE_INVALID`.                                                     | G3         |
| 4    | `TestAliases`                           | `email_spec` fails three ways (`EMAIL_INVALID`, `MIN_LENGTH`, `MAX_LENGTH`). `token` too long. `url_spec` rejects `javascript:`, `ftp://`, and over-long URLs. A `WithAlias` alias reports the underlying rule.                                                         | G3         |
| 5    | `TestRangeRules`                        | `min`, `max`, `gte`, `lte` on a string, int, uint, float, slice, map, and array give the right suffix and wording. String length counts runes (`日本語` is 3).                                                                                                          | G3         |
| 6    | `TestStrictRules`                       | `hex_color`: valid and invalid forms (`#fff`, no `#`, 8 digits, trailing newline, empty). `notblank`: empty, spaces, tabs, Unicode spaces fail, and a zero-width space passes.                                                                                          | G3         |
| 7    | `TestFieldNames`                        | `json`, `query`, and `path` names are used. `json` beats `query` beats `path`. `json:"-"`, `json:",omitempty"` with no name, and no tag fall through to the next tag or the Go name.                                                                                    | G2         |
| 8    | `TestFieldPaths`                        | Nested struct, nested pointer, slice index, map key, anonymous root, by-value root, and generic root ✓ (`paged[int]`) all give clean paths with no root type name.                                                                                                      | G2         |
| 9    | `TestMessagesDoNotEchoInput`            | Fail `min`, `max`, `oneof`, `email_spec`, `hex_color`, and `user_password`-style aliases with a distinctive value. It must not appear in any field, reason, or message.                                                                                                 | G4         |
| 10   | `TestValidate_InvalidInput` ✓           | `nil`, a string, a nil `*struct`, and `time.Time` return `ErrValidationExecutionFailed` and not `ErrValidationFailed`. Extend the existing test with the last two.                                                                                                      | G5         |
| 11   | `TestValidate_ErrorShape`               | The result matches `ErrValidationFailed` with `errors.Is`, has code `INVALID_ARGUMENT`, and carries the library error as its cause. `ErrValidationFailed` itself has no details after a failed call, and two calls do not share violations.                             | G1, G6     |
| 12   | `TestValidate_Concurrent`               | Many goroutines validate valid and invalid requests against one `Validator`. Run with `-race`.                                                                                                                                                                          | G6         |
| 13   | `TestOptions`                           | A later option overrides a default alias. `WithDescriber` overrides a built-in. A nil describer falls back to `VALUE_INVALID`. `WithTagNameFunc` replaces the extractor. `WithValidation` ✓ works. `New` panics on a restricted alias and on an invalid registration ✓. | G3, config |

### Running the tests

```bash
go test -race ./internal/validatorx/...

# coverage
go test -race -coverprofile=cover.out ./internal/validatorx/...
go tool cover -func=cover.out
```
