# `internal/validatorx`

A thin wrapper around [go-playground/validator](https://github.com/go-playground/validator)
that turns struct-tag validation failures into a single AIP-193 error.

- **Complete:** one call reports every invalid field, not just the first.
- **Client-shaped:** field paths use the names clients send, taken from the `json`, `query`, and `path` tags, never the root type name. A Go field name appears only when a field has no usable tag.
- **Safe:** messages never echo submitted values.

## Contents

1. [Why a wrapper](#why-a-wrapper)
2. [Usage](#usage)
3. [Guarantees and non-guarantees](#guarantees-and-non-guarantees)
4. [Built-in rules](#built-in-rules)
5. [How it works](#how-it-works)
6. [Configuration](#configuration)
7. [Design decisions](#design-decisions)
8. [Known limitations](#known-limitations)
9. [Testing](#testing)

---

## Why a wrapper

The API reports every client-facing error in the AIP-193 format, so an invalid
request has to become a structured error with a stable reason and per-field
details. The validator library's own errors are written for developers, not for
that contract. This package converts them, so every endpoint reports invalid
requests the same way and new rules are added in one place.

## Usage

### Validate a request

```go
type CreateUserRequest struct {
    Email    string `json:"email"    validate:"required,email_spec"`
    Password string `json:"password" validate:"required,user_password"`
    Color    string `json:"color"    validate:"omitempty,hex_color"`
    Website  string `json:"website"  validate:"omitempty,url_spec"`
    Role     string `json:"role"     validate:"oneof=admin member"`
}

v := validatorx.New(
    validatorx.WithAlias("user_password", "min=12,max=255"),
)

if err := v.Validate(&req); err != nil {
    return err // already an AIP-193 error; no further mapping needed
}
```

A failing request produces one error carrying every violation.

### Field names

Fields are named after the tag that binds them to the request, so a struct can
mix sources and every violation still uses the name the client sent:

```go
type ListMessagesRequest struct {
    ChannelID string `path:"channelId" validate:"required,uuid"`
    Limit     int    `query:"limit"    validate:"omitempty,min=1,max=100"`
}

type UpdateEmailRequest struct {
    Password string `json:"password" validate:"required,user_password"`
    NewEmail string `json:"newEmail" validate:"required,email_spec"`
}
// violations are reported as "channelId", "limit", "password", and "newEmail"
```

If a field has more than one of these tags, `json` wins over `query`, and
`query` over `path`. For a different source of names, replace the extractor with
`WithTagNameFunc(TagNames("yaml"))`.

### Custom rules

```go
v := validatorx.New(
    validatorx.WithValidation("slug", validateSlug,
        validatorx.Fixed("SLUG_INVALID", "Must be a valid slug.")),
    validatorx.WithAlias("short_text", "notblank,max=140"),
)
```

## Guarantees

| #   | Guarantee                                                                                                                                                                                                                                        | Mechanism                                                                                                                      |
| --- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------ |
| G1  | **Complete reporting.** Every failing field is reported in a single error. A valid struct, passed by value or by pointer, returns `nil`.                                                                                                         | The library collects all failures, and each one becomes its own field violation.                                               |
| G2  | **Client-facing paths.** Field paths use the `json`, `query`, or `path` tag name, in that priority order. They fall back to the Go name when a field has no usable tag, include nesting and slice indexes, and never contain the root type name. | A tag-name function registered at construction (`TagNames`), plus stripping of the root type prefix.                           |
| G3  | **Stable, well-formed reasons.** Every violation has a non-empty `UPPER_SNAKE_CASE` reason and a message. A tag with no description gets a derived reason and a generic message, never a panic or a blank.                                       | A per-tag describer lookup, with a sanitizing fallback.                                                                        |
| G4  | **Aliases report the real rule.** An alias reports the underlying rule that failed. `email_spec` yields `EMAIL_INVALID`, `MIN_LENGTH`, or `MAX_LENGTH`, never an alias name.                                                                     | Describers are keyed by the alias-expanded tag (`ActualTag`).                                                                  |
| G5  | **Kind-aware wording.** `min`, `max`, `gte`, and `lte` say characters for strings, a bare value for numbers, and items for slices, maps, and arrays, with a matching reason suffix.                                                              | A range describer that switches on the field's kind.                                                                           |
| G6  | **No input echo.** Built-in messages and reasons never contain the submitted value.                                                                                                                                                              | Describers use only the rule's parameter, never the field's value.                                                             |
| G7  | **Strict built-in rules.** `hex_color` accepts exactly `#RRGGBB`, with no shorthand and no empty string. `notblank` rejects empty and whitespace-only strings. Both reject non-strings.                                                          | Anchored regex and a kind check for `hex_color`, and a trim and kind check for `notblank`.                                     |
| G8  | **Misuse is not a client error.** Validating `nil`, a non-struct, or a nil pointer returns `ErrValidationExecutionFailed` (internal), never a 400. The original error is kept as the cause.                                                      | Anything that is not a set of field failures is classified as an execution failure.                                            |
| G9  | **Fail-fast configuration.** `New` panics on an invalid alias or rule. Options run after the defaults, so they override them, and later options override earlier ones.                                                                           | `mustRegister`, and options applied in order after `applyDefaults`.                                                            |
| G10 | **Concurrency safe, nothing shared is mutated.** One `Validator` can serve concurrent requests. Validation never modifies the package-level sentinels.                                                                                           | All configuration happens in `New`. The describer map is read-only afterwards, and error details go on a copy of the sentinel. |

### Non-guarantees

- **Not a security boundary on its own.** It checks shape and format. Authorization, uniqueness, and cross-record rules belong elsewhere.
- **No violation ordering.** Struct fields come back in declaration order today, but entries under a map are unordered. Clients and tests should treat the list as a set.
- **Messages are not a contract.** Clients should switch on `reason`. Message wording and language may change.
- **No localization.** Messages are English.
- **Custom describers are trusted.** A describer you supply receives the full field error, including the submitted value. V6 holds for the built-ins only.

---

## Built-in rules

### Tags and aliases registered by default

| Tag          | Kind   | Definition                                                                                  |
| ------------ | ------ | ------------------------------------------------------------------------------------------- |
| `email_spec` | alias  | `email,min=6,max=255`                                                                       |
| `token`      | alias  | `max=1024`                                                                                  |
| `url_spec`   | alias  | `http_url,max=2048`                                                                         |
| `hex_color`  | custom | Exactly `#RRGGBB`. Empty strings are rejected, so pair with `omitempty` for optional fields |
| `notblank`   | custom | At least one non-whitespace character                                                       |

### Default descriptions

| Underlying tag | Reason                                   | Message                                    |
| -------------- | ---------------------------------------- | ------------------------------------------ |
| `required`     | `REQUIRED`                               | This field is required.                    |
| `notblank`     | `WHITESPACE_ONLY`                        | Cannot consist entirely of whitespace.     |
| `email`        | `EMAIL_INVALID`                          | Must be a valid email address.             |
| `alphanum`     | `ALPHANUMERIC_INVALID`                   | Must contain only letters and numbers.     |
| `hex_color`    | `HEX_COLOR_INVALID`                      | Must be a valid hex color (e.g., #FF5733). |
| `uuid`         | `UUID_INVALID`                           | Must be a valid UUID.                      |
| `url`          | `URL_INVALID`                            | Must be a valid URL.                       |
| `http_url`     | `URL_INVALID`                            | Must be a valid http or https URL.         |
| `eqfield`      | `FIELD_MISMATCH`                         | Must match the related field.              |
| `oneof`        | `CHOICE_INVALID`                         | Must be one of: a, b, c.                   |
| `ne`           | `VALUE_INVALID`                          | Galue cannot be X.                         |
| `min`, `gte`   | `MIN_LENGTH` / `MIN_VALUE` / `MIN_ITEMS` | Wording depends on the field kind.         |
| `max`, `lte`   | `MAX_LENGTH` / `MAX_VALUE` / `MAX_ITEMS` | Wording depends on the field kind.         |

Any other tag falls back to a derived reason (see [Fallback reasons](#fallback-reasons)).

---

## How it works

```mermaid
flowchart TD
    A["Validate(s)"] --> B["validator.Struct(s)"]
    B -->|nil| C["return nil"]
    B -->|not a set of field failures| D["ErrValidationExecutionFailed + cause"]
    B -->|field failures| E["for each failure"]
    E --> F["strip root type prefix from namespace"]
    E --> G["describe by ActualTag"]
    G -->|found| H["reason, message"]
    G -->|missing| I["derived reason, Invalid value."]
    F --> J["FieldViolation"]
    H --> J
    I --> J
    J --> K["ErrValidationFailed + BadRequest detail + cause"]
```

### 1. Construction (`New`)

1. Create the library validator with required-struct checking enabled, so `required` on a nested struct field means the struct is not its zero value.
2. Load the default describers.
3. Apply defaults: the `json`/`query`/`path` tag-name function, the three aliases, and the two custom rules.
4. Apply caller options in order.

Everything mutable happens here. After `New` returns, the `Validator` is only read.

### 2. Field paths

The library reports namespaces like `CreateUserRequest.Address.Items[0].Name`,
using whatever name the tag-name function returns. This package:

- Registers `TagNames("json", "query", "path")` by default: the tags that bind a request body, query string, and URL path. `TagNames` picks the first usable name among the given struct-tag keys, ignoring options after a comma (`json:"id,omitempty"` gives `id`). A name of `""` or `"-"` is skipped, and a field with no usable tag keeps its Go name.
- Lets callers change the keys with `WithTagNameFunc`.
- Computes the root prefix (the dereferenced type name plus a dot, or empty for anonymous structs) and trims it from each namespace.

The result is a path like `address.items[0].name`, exactly what the client sent.

### 3. Describing a failure

Each failure is looked up by `ActualTag()`, the underlying rule after alias
expansion. A failing `email_spec` is reported as whichever of `email`, `min`,
or `max` actually failed, so aliases need no describers of their own.

### 4. Range wording

`min`, `max`, `gte`, and `lte` share a describer that picks a message and
reason suffix from the field's kind: slices, maps, and arrays use `_ITEMS`; any integer or
float kind uses `_VALUE`; everything else (strings) uses `_LENGTH`. String length is counted in
characters, not bytes.

### 5. Fallback reasons

For a tag with no describer, the reason is derived from the tag name by
upper-casing it, collapsing every run of non-alphanumerics into `_`, trimming
underscores, and appending `_INVALID`. A tag starting with a digit gets a
`TAG_` prefix, and an empty result becomes `VALUE_INVALID`. This also handles
OR groups such as `eq=|hex_color`, which becomes `EQ_HEX_COLOR_INVALID`. The message is the generic `Invalid value.`.

### 6. Error assembly

Violations are attached to `ErrValidationFailed` as one `errs.BadRequest`
detail, and the original library error is kept as the cause for server-side
logs. Misuse (nothing to validate) returns `ErrValidationExecutionFailed` with
its cause instead. That is a programming error and surfaces as a 500, not a 400.

---

## Configuration

All configuration is through options passed to `New`.

| Option                       | Purpose                                                                                     |
| ---------------------------- | ------------------------------------------------------------------------------------------- |
| `WithAlias(alias, tags)`     | Register one tag alias, such as `user_password` for `min=12,max=255`                        |
| `WithAliases(map)`           | Register several aliases at once                                                            |
| `WithValidation(tag, fn, d)` | Register a custom rule and its describer. A nil describer uses the fallback                 |
| `WithDescriber(tag, d)`      | Set how an existing tag (built-in or custom) is reported. Takes precedence over the default |
| `WithTagNameFunc(fn)`        | Replace how field names are derived (default: `TagNames("json", "query", "path")`)          |

Options run after the defaults, so any of them can override a default.

---

## Design decisions

**Describers keyed by the underlying tag.** Keying by the alias would need a
describer per alias and could not say which constraint failed. Keying by
`ActualTag` means one description per real rule, and every alias gets accurate
messages for free.

**Reasons are the contract, messages are not.** Clients switch on `reason`.
Wording can be improved or reworded without a breaking change, and the reasons
follow AIP-193's `UPPER_SNAKE_CASE` convention.

**Never echo the value.** A validation error is a good place to leak
something: a password in a 400, a token in a log. Built-in describers only use
rule parameters. A custom describer needs the same care.

**Strip the root type name instead of rebuilding paths.** The library already
computes correct namespaces, including nesting and indexes. Trimming one known
prefix is simpler and less error-prone than reconstructing the path.

**Built for request input.** Field names come from the tags that bind a
request: `json` for the body, `query` for the query string, and `path` for URL
parameters, checked in that order. A struct that mixes sources still reports
every field under the name the client used. A package validating some other
input can swap the extractor with `WithTagNameFunc`.

**Name fields, don't restrict them.** The tag-name function affects only how a
failure is labeled. Which fields are validated is decided by the `validate`
tag, so no field is excluded by having an unexpected tag.

**Panic in `New`, return errors from `Validate`.** A bad alias is a coding
mistake and should stop startup, like `regexp.MustCompile`. A bad request is
an expected runtime outcome and becomes an error.

**Separate execution failures from validation failures.** Passing `nil` to
`Validate` is a bug in the caller. Reporting it as a client 400 would hide it
and blame the client.

**Immutable after construction.** There are no locks and no setters, so the
`Validator` is safe to share by design rather than by synchronization.

**Strict `hex_color`.** The pattern requires a leading `#` and six hex digits.
A permissive rule would let three-digit and eight-digit forms through and force
every consumer to normalize them.

---

## Testing

All tests are unit tests.

### How each guarantee is tested

| Guarantee                                | How it is tested                                                                                                                                                                                                                                                                                                                                                                 | Tests                                                                                                                                                                                                                                                                                                             |
| ---------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| G1 Complete reporting                    | A struct with several invalid fields yields one violation per field, compared as a set. A valid struct returns `nil`, by value and by pointer. A single error carries all violations, not one error per field.                                                                                                                                                                   | `TestValidate_ReportsEveryViolation`, `TestValidate_ValidStructReturnsNil`, `TestValidate_AcceptsValueAndPointer`                                                                                                                                                                                                 |
| G2 Client-facing paths                   | `json`, `query`, and `path` names are each used. When a field has several, `json` beats `query` beats `path`. `TagNames` strips tag options after a comma and skips `""` and `"-"`. Untagged fields fall back to the Go name. Nested structs and slice indexes produce paths like `address.items[0].name`. Root type name is stripped for named, pointer, and anonymous structs. | `TestFieldPaths_UseJSONName`, `TestFieldPaths_UseQueryAndPathNames`, `TestFieldPaths_TagPriority`, `TestFieldPaths_FallBackToGoName`, `TestFieldPaths_NestedAndIndexed`, `TestFieldPaths_StripRootTypeName`, `TestFieldPaths_AnonymousStruct`, `TestTagNames_SkipsEmptyAndDash`, `TestTagNames_IgnoresTagOptions` |
| G3 Stable, well-formed reasons           | Every default tag has a fixture that fails it and checks its exact reason and message. Every reason produced matches `^[A-Z][A-Z0-9_]*$`. Unknown tags use the fallback, and the fallback is tested on OR groups, digit-leading tags, and symbols-only input.                                                                                                                    | `TestDefaults_EveryRuleHasADescription`, `TestDefaults_ReasonsAreWellFormed`, `TestDescribe_UnknownTagUsesFallback`, `TestFallbackReason`                                                                                                                                                                         |
| G4 Aliases report the real rule          | `email_spec` is failed three ways: not an email, too short, too long. Each yields `EMAIL_INVALID`, `MIN_LENGTH`, and `MAX_LENGTH` respectively. Same for `token` and `url_spec`. A user-defined alias behaves the same.                                                                                                                                                          | `TestAliases_EmailSpecReportsUnderlyingRule`, `TestAliases_TokenAndURLSpec`, `TestAliases_UserDefinedAliasReportsUnderlyingRule`                                                                                                                                                                                  |
| G5 Kind-aware wording                    | `min` and `max` on a string, an int, a float, a slice, and a map each produce the matching reason suffix and message. `gte` and `lte` match their `min` and `max` counterparts. String length counts characters, not bytes, checked with multi-byte input.                                                                                                                       | `TestRange_StringNumberAndCollectionWording`, `TestRange_GteLteMatchMinMax`, `TestRange_StringLengthCountsCharacters`                                                                                                                                                                                             |
| G6 No input echo                         | Every built-in rule is failed with a distinctive sentinel value, and no reason, message, or field in the result contains it. Covers a short password, a bad email, a bad `oneof` choice, and a hex color.                                                                                                                                                                        | `TestMessages_NeverEchoSubmittedValue`                                                                                                                                                                                                                                                                            |
| G7 Strict built-in rules                 | `hex_color` is tested against valid and invalid inputs: 3-digit, 8-digit, missing `#`, non-hex, empty, trailing newline, and non-string fields. `notblank` is tested against empty, spaces, tabs, newlines, Unicode spaces, padded text, and non-string fields.                                                                                                                  | `TestHexColor_Table`, `TestHexColor_RejectsNonString`, `TestNotBlank_Table`, `TestNotBlank_RejectsNonString`                                                                                                                                                                                                      |
| G8 Misuse is not a client error          | `nil`, an int, a string, a map, a nil struct pointer, and `time.Time` each return `ErrValidationExecutionFailed` and not `ErrValidationFailed`, with the cause attached. A normal failure keeps the library error as its cause.                                                                                                                                                  | `TestValidate_ProgrammingErrorsAreExecutionFailures`, `TestValidate_ValidationFailureKeepsCause`                                                                                                                                                                                                                  |
| G9 Fail-fast configuration               | A restricted alias name and an invalid rule registration panic in `New`. An option overrides a default alias, a default describer, and the tag-name function. When two options target the same tag, the later one wins.                                                                                                                                                          | `TestNew_PanicsOnInvalidAlias`, `TestNew_PanicsOnInvalidValidation`, `TestNew_OptionsOverrideDefaults`, `TestNew_LaterOptionWins`, `TestWithValidation_NilDescriberUsesFallback`, `TestWithTagNameFunc_ReplacesExtractor`                                                                                         |
| G10 Concurrency safe, no shared mutation | Many goroutines validate valid and invalid structs against one `Validator` under `-race`. After failing validations, the package-level sentinels still carry no details, and a following valid call still returns `nil`.                                                                                                                                                         | `TestValidate_ConcurrentUseIsRaceFree`, `TestValidate_DoesNotMutateSentinels`                                                                                                                                                                                                                                     |

### Mutation checks

For each guarantee, apply one targeted break to the implementation and confirm
that the listed tests fail.

| #   | Break                                                                         | Expected to fail                                                                           |
| --- | ----------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------ |
| G1  | Build violations from only the first failure (`verrs[:1]`)                    | `TestValidate_ReportsEveryViolation`                                                       |
| G2  | Remove the `strings.TrimPrefix` of the root type name                         | `TestFieldPaths_StripRootTypeName`, `TestFieldPaths_NestedAndIndexed`                      |
| G2  | `namespacePrefix` stops dereferencing pointers                                | `TestValidate_AcceptsValueAndPointer` (path assertion), `TestFieldPaths_StripRootTypeName` |
| G2  | `TagNames` returns `fld.Name` unconditionally                                 | `TestFieldPaths_UseJSONName`, `TestFieldPaths_TagPriority`                                 |
| G2  | Swap the key order to `"path", "query", "json"`                               | `TestFieldPaths_TagPriority`                                                               |
| G2  | Default registers `TagNames("json")` only                                     | `TestFieldPaths_UseQueryAndPathNames`                                                      |
| G2  | `TagNames` stops cutting at the comma                                         | `TestTagNames_IgnoresTagOptions`                                                           |
| G3  | `fallbackReason` drops the `TAG_` prefix for digit-leading tags               | `TestFallbackReason`                                                                       |
| G3  | `describe` returns an empty reason for unknown tags                           | `TestDescribe_UnknownTagUsesFallback`, `TestDefaults_ReasonsAreWellFormed`                 |
| G4  | `describe` looks up `fe.Tag()` instead of `fe.ActualTag()`                    | `TestAliases_EmailSpecReportsUnderlyingRule`, `TestAliases_TokenAndURLSpec`                |
| G5  | `rangeDescriber` always returns the `_LENGTH` branch                          | `TestRange_StringNumberAndCollectionWording`                                               |
| G5  | Widen the numeric branch to include `reflect.String`                          | `TestRange_StringNumberAndCollectionWording`                                               |
| G6  | `describeOneOf` appends `fe.Value()` to its message                           | `TestMessages_NeverEchoSubmittedValue`                                                     |
| G7  | `hexColorRE` drops its `^` and `$` anchors                                    | `TestHexColor_Table`                                                                       |
| G7  | `validateNotBlank` drops `strings.TrimSpace`                                  | `TestNotBlank_Table`                                                                       |
| G8  | Treat a non-`ValidationErrors` result as `ErrValidationFailed`                | `TestValidate_ProgrammingErrorsAreExecutionFailures`                                       |
| G9  | `mustRegister` swallows the registration error                                | `TestNew_PanicsOnInvalidValidation`                                                        |
| G9  | Apply options before `applyDefaults`                                          | `TestNew_OptionsOverrideDefaults`                                                          |
| G10 | Attach details by mutating the shared `ErrValidationFailed` instead of a copy | `TestValidate_DoesNotMutateSentinels`, `TestValidate_ConcurrentUseIsRaceFree`              |

### Running the tests

```bash
# all tests
go test -race ./internal/validatorx/...

# coverage
go test -race -coverprofile=cover.out ./internal/validatorx/...
go tool cover -func=cover.out
```
