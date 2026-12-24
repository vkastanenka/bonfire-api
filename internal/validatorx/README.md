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
8. [Testing](#testing)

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
and the root type name plus its dot is trimmed from the front. Anonymous root
structs have no type name, so nothing is trimmed.

**Describing a failure.** Each failure is looked up by its underlying tag
(`ActualTag`), so aliases need no describers of their own. A missing or nil
describer falls back to `VALUE_INVALID` and `Invalid value.`.

---

## Options

Options run in order after the defaults, so a later option overrides an earlier
one, and any option overrides a default.

| Option                       | Purpose                                                                            |
| ---------------------------- | ---------------------------------------------------------------------------------- |
| `WithAlias(alias, tags)`     | Register one tag alias                                                             |
| `WithAliases(map)`           | Register several aliases                                                           |
| `WithValidation(tag, fn, d)` | Register a custom rule and its describer. A nil describer uses the generic message |
| `WithDescriber(tag, d)`      | Set or replace the describer for an existing tag. Nil uses the generic message     |
| `WithTagNameFunc(fn)`        | Replace the field-name extractor. `TagNames(keys...)` builds the default style     |

`New` panics on a restricted alias (such as one that shadows a built-in tag) and
on an invalid rule registration.

---

## Testing

### Test types

| Type | Needs   | Covers                                                                                                                                                                                                      |
| ---- | ------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Unit | Nothing | Rule reasons and messages, aliases, range rules by field kind, strict rules, field naming and paths, option override order, constructor panics, misuse handling, and concurrent use under the race detector |

### How each guarantee is tested

| Guarantee                | How it is tested                                                                                                                                                                                                                                                                                                                                     | Tests                                                                                               |
| ------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------- |
| G1 Complete reporting    | A valid struct returns `nil`. A struct with several invalid fields returns every violation in one error, including a ten-field struct covering every naming rule and a nested slice path.                                                                                                                                                            | `TestValidate_Valid`, `TestValidate_ReportsFieldViolations`, `TestFieldNames`, `TestFieldPaths`     |
| G2 Client-facing paths   | `json`, `query`, and `path` names are used, with `json` beating `query` beating `path`. `json:"-"`, a name-less `json:",omitempty"`, and no tag fall through to the next tag or the Go name. Nested struct, nested pointer, slice index, map key, anonymous root, generic root, and by-value root all give paths with no root type name.             | `TestFieldNames`, `TestFieldPaths`, `TestValidate_ReportsFieldViolations`, `TestEmbeddedStructPath` |
| G3 Stable reasons        | One case per default rule with the exact reason and message. An unmapped tag gives `VALUE_INVALID`. Aliases report the underlying failing rule. Range rules adapt to string (runes), numeric, and collection kinds. Strict rules are checked at their boundaries and against non-string fields. Overrides and fallbacks are checked through options. | `TestDefaultRules`, `TestAliases`, `TestRangeRules`, `TestStrictRules`, `TestOptions`               |
| G4 No input echo         | Fail representative rules (`min`, `max`, `oneof`, `email_spec`, `hex_color`, and a password-style alias) with a distinctive value, then assert it appears in no field, reason, or message. `eqfield` is separately checked not to leak the Go field name.                                                                                            | `TestDefaultRules/eqfield`                                                                          |
| G5 Misuse is not a 400   | `nil`, a string, an int, a nil struct pointer, and `time.Time` each return `ErrValidationExecutionFailed`, never `ErrValidationFailed`, with the `InvalidValidationError` cause preserved.                                                                                                                                                           | `TestValidate_InvalidInput`                                                                         |
| G6 Safe to share         | 32 goroutines validate valid and invalid requests against one `Validator` under `-race`, then the sentinel is checked to have no details. Error shape (code, `errors.Is`, cause, no shared violations between calls) is checked directly.                                                                                                            | `TestValidate_Concurrent`                                                                           |
| Construction and options | A later option overrides an earlier one and any default. A nil describer falls back to the generic message. `New` panics on a restricted alias and an invalid registration. An unknown tag panics at first use.                                                                                                                                      | `TestOptions`, `TestUndefinedTagPanicsAtFirstUse`                                                   |

### Running the tests

```bash
go test -race ./internal/validatorx/...

go test -race -coverprofile=cover.out ./internal/validatorx/...
go tool cover -func=cover.out
```
