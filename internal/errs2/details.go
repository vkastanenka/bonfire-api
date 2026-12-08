package errs

import (
	"maps"
	"slices"
	"strconv"
	"time"
)

// https://github.com/googleapis/googleapis/blob/master/google/rpc/error_details.proto

const typePrefix = "type.googleapis.com/google.rpc."

// Standard Google RPC error detail type URLs used for structured error payloads.
const (
	DetailErrorInfo           = typePrefix + "ErrorInfo"
	DetailRetryInfo           = typePrefix + "RetryInfo"
	DetailDebugInfo           = typePrefix + "DebugInfo"
	DetailQuotaFailure        = typePrefix + "QuotaFailure"
	DetailPreconditionFailure = typePrefix + "PreconditionFailure"
	DetailBadRequest          = typePrefix + "BadRequest"
	DetailRequestInfo         = typePrefix + "RequestInfo"
	DetailResourceInfo        = typePrefix + "ResourceInfo"
	DetailHelp                = typePrefix + "Help"
	DetailLocalizedMessage    = typePrefix + "LocalizedMessage"
)

// Detail is a structured error payload attached to an Error. The interface is
// sealed: only the detail types in this package implement it, which lets the
// package deep-copy details on ingestion, stamp their "@type" field, and
// decide which are safe to expose to clients.
//
// Detail values are copied when attached to an Error, so mutating a value after
// passing it in (or one returned by Error.Details) never affects the Error.
type Detail interface {
	// TypeURL returns the google.rpc type URL of the detail.
	TypeURL() string

	// clone returns a deep copy with its Type field stamped.
	clone() Detail
	// clientSafe reports whether the detail may be sent to clients.
	clientSafe() bool
}

// ErrorInfo identifies the proximate cause and domain of an error.
type ErrorInfo struct {
	Type     string            `json:"@type"`
	Reason   string            `json:"reason"`
	Domain   string            `json:"domain"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// NewErrorInfo returns a populated ErrorInfo. Metadata entries with keys that
// do not match [a-z][a-zA-Z0-9-_]+ (2..64 chars) are dropped.
func NewErrorInfo(reason, domain string, metadata map[string]string) ErrorInfo {
	return ErrorInfo{
		Type:     DetailErrorInfo,
		Reason:   reason,
		Domain:   domain,
		Metadata: cloneMetadata(nil, metadata),
	}
}

// TypeURL returns DetailErrorInfo.
func (ErrorInfo) TypeURL() string { return DetailErrorInfo }

func (d ErrorInfo) clone() Detail {
	d.Type = DetailErrorInfo
	d.Metadata = cloneMetadata(nil, d.Metadata)
	return d
}

func (ErrorInfo) clientSafe() bool { return true }

// RetryInfo describes how long a client should wait before retrying a request.
type RetryInfo struct {
	Type       string `json:"@type"`
	RetryDelay string `json:"retryDelay"`
}

// NewRetryInfo formats delay as a proto3 JSON duration (such as "90s" or
// "1.5s") and returns a populated RetryInfo. Negative delays clamp to "0s".
func NewRetryInfo(delay time.Duration) RetryInfo {
	return RetryInfo{
		Type:       DetailRetryInfo,
		RetryDelay: formatDelay(delay),
	}
}

// TypeURL returns DetailRetryInfo.
func (RetryInfo) TypeURL() string { return DetailRetryInfo }

func (d RetryInfo) clone() Detail {
	d.Type = DetailRetryInfo
	return d
}

func (RetryInfo) clientSafe() bool { return true }

// formatDelay renders d as seconds with up to nine fractional digits using
// integer math, avoiding float formatting edge cases.
func formatDelay(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	secs := int64(d / time.Second)
	nanos := int64(d % time.Second)

	buf := make([]byte, 0, 24)
	buf = strconv.AppendInt(buf, secs, 10)
	if nanos != 0 {
		var frac [9]byte
		for i := len(frac) - 1; i >= 0; i-- {
			frac[i] = byte('0' + nanos%10)
			nanos /= 10
		}
		n := len(frac)
		for frac[n-1] == '0' {
			n--
		}
		buf = append(buf, '.')
		buf = append(buf, frac[:n]...)
	}
	buf = append(buf, 's')
	return string(buf)
}

// DebugInfo holds debugging details and stack entries for an error. It is never
// sent to clients by ResponseFormatter.
type DebugInfo struct {
	Type         string   `json:"@type"`
	Detail       string   `json:"detail"`
	StackEntries []string `json:"stackEntries,omitempty"`
}

// NewDebugInfo returns a populated DebugInfo.
func NewDebugInfo(detail string, stack ...string) DebugInfo {
	return DebugInfo{
		Type:         DetailDebugInfo,
		Detail:       detail,
		StackEntries: slices.Clone(stack),
	}
}

// TypeURL returns DetailDebugInfo.
func (DebugInfo) TypeURL() string { return DetailDebugInfo }

func (d DebugInfo) clone() Detail {
	d.Type = DetailDebugInfo
	d.StackEntries = slices.Clone(d.StackEntries)
	return d
}

func (DebugInfo) clientSafe() bool { return false }

// QuotaViolation describes a single quota limit that was exceeded.
type QuotaViolation struct {
	Subject          string            `json:"subject"`
	Description      string            `json:"description"`
	APIService       string            `json:"apiService,omitempty"`
	QuotaMetric      string            `json:"quotaMetric,omitempty"`
	QuotaID          string            `json:"quotaId,omitempty"`
	QuotaDimensions  map[string]string `json:"quotaDimensions,omitempty"`
	QuotaValue       int64             `json:"quotaValue,omitempty"`
	FutureQuotaValue *int64            `json:"futureQuotaValue,omitempty"`
}

// NewQuotaViolation returns a QuotaViolation; set the optional fields directly.
func NewQuotaViolation(subject, description string) QuotaViolation {
	return QuotaViolation{Subject: subject, Description: description}
}

func (v QuotaViolation) clone() QuotaViolation {
	v.QuotaDimensions = maps.Clone(v.QuotaDimensions)
	if v.FutureQuotaValue != nil {
		f := *v.FutureQuotaValue
		v.FutureQuotaValue = &f
	}
	return v
}

func cloneQuotaViolations(vs []QuotaViolation) []QuotaViolation {
	out := make([]QuotaViolation, len(vs))
	for i := range vs {
		out[i] = vs[i].clone()
	}
	return out
}

// QuotaFailure lists quota limit violations for a failed request.
type QuotaFailure struct {
	Type       string           `json:"@type"`
	Violations []QuotaViolation `json:"violations"`
}

// NewQuotaFailure returns a populated QuotaFailure.
func NewQuotaFailure(violations ...QuotaViolation) QuotaFailure {
	return QuotaFailure{
		Type:       DetailQuotaFailure,
		Violations: cloneQuotaViolations(violations),
	}
}

// TypeURL returns DetailQuotaFailure.
func (QuotaFailure) TypeURL() string { return DetailQuotaFailure }

func (d QuotaFailure) clone() Detail {
	d.Type = DetailQuotaFailure
	d.Violations = cloneQuotaViolations(d.Violations)
	return d
}

func (QuotaFailure) clientSafe() bool { return true }

// PreconditionViolation describes a single failed precondition.
type PreconditionViolation struct {
	Type        string `json:"type"`
	Subject     string `json:"subject"`
	Description string `json:"description"`
}

// NewPreconditionViolation returns a PreconditionViolation.
func NewPreconditionViolation(violationType, subject, description string) PreconditionViolation {
	return PreconditionViolation{
		Type:        violationType,
		Subject:     subject,
		Description: description,
	}
}

// PreconditionFailure lists preconditions that failed before or during an
// operation.
type PreconditionFailure struct {
	Type       string                  `json:"@type"`
	Violations []PreconditionViolation `json:"violations"`
}

// NewPreconditionFailure returns a populated PreconditionFailure.
func NewPreconditionFailure(violations ...PreconditionViolation) PreconditionFailure {
	return PreconditionFailure{
		Type:       DetailPreconditionFailure,
		Violations: cloneSlice(violations),
	}
}

// TypeURL returns DetailPreconditionFailure.
func (PreconditionFailure) TypeURL() string { return DetailPreconditionFailure }

func (d PreconditionFailure) clone() Detail {
	d.Type = DetailPreconditionFailure
	d.Violations = cloneSlice(d.Violations)
	return d
}

func (PreconditionFailure) clientSafe() bool { return true }

// FieldViolation describes a single invalid request field.
//
// LocalizedMessage is a plain nested message in the proto, so it is emitted
// without "@type".
type FieldViolation struct {
	Field            string            `json:"field"`
	Description      string            `json:"description"`
	Reason           string            `json:"reason,omitempty"`
	LocalizedMessage *LocalizedMessage `json:"localizedMessage,omitempty"`
}

// NewFieldViolation returns a FieldViolation.
func NewFieldViolation(field, description, reason string) FieldViolation {
	return FieldViolation{
		Field:       field,
		Description: description,
		Reason:      reason,
	}
}

// WithLocalizedMessage returns a copy of v with a nested localized message.
func (v FieldViolation) WithLocalizedMessage(locale, message string) FieldViolation {
	v.LocalizedMessage = &LocalizedMessage{Locale: locale, Message: message}
	return v
}

func (v FieldViolation) clone() FieldViolation {
	if m := v.LocalizedMessage; m != nil {
		c := *m
		c.Type = "" // nested messages never carry @type
		v.LocalizedMessage = &c
	}
	return v
}

func cloneFieldViolations(vs []FieldViolation) []FieldViolation {
	out := make([]FieldViolation, len(vs))
	for i := range vs {
		out[i] = vs[i].clone()
	}
	return out
}

// BadRequest lists field-level validation failures for an invalid request.
type BadRequest struct {
	Type            string           `json:"@type"`
	FieldViolations []FieldViolation `json:"fieldViolations"`
}

// NewBadRequest returns a populated BadRequest.
func NewBadRequest(violations ...FieldViolation) BadRequest {
	return BadRequest{
		Type:            DetailBadRequest,
		FieldViolations: cloneFieldViolations(violations),
	}
}

// TypeURL returns DetailBadRequest.
func (BadRequest) TypeURL() string { return DetailBadRequest }

func (d BadRequest) clone() Detail {
	d.Type = DetailBadRequest
	d.FieldViolations = cloneFieldViolations(d.FieldViolations)
	return d
}

func (BadRequest) clientSafe() bool { return true }

// RequestInfo carries request correlation and serving metadata.
type RequestInfo struct {
	Type        string `json:"@type"`
	RequestID   string `json:"requestId"`
	ServingData string `json:"servingData,omitempty"`
}

// NewRequestInfo returns a populated RequestInfo.
func NewRequestInfo(requestID, servingData string) RequestInfo {
	return RequestInfo{
		Type:        DetailRequestInfo,
		RequestID:   requestID,
		ServingData: servingData,
	}
}

// TypeURL returns DetailRequestInfo.
func (RequestInfo) TypeURL() string { return DetailRequestInfo }

func (d RequestInfo) clone() Detail {
	d.Type = DetailRequestInfo
	return d
}

func (RequestInfo) clientSafe() bool { return true }

// ResourceInfo describes the resource involved in a failed operation.
type ResourceInfo struct {
	Type         string `json:"@type"`
	ResourceType string `json:"resourceType"`
	ResourceName string `json:"resourceName"`
	Owner        string `json:"owner,omitempty"`
	Description  string `json:"description,omitempty"`
}

// NewResourceInfo returns a populated ResourceInfo.
func NewResourceInfo(resType, name, owner, desc string) ResourceInfo {
	return ResourceInfo{
		Type:         DetailResourceInfo,
		ResourceType: resType,
		ResourceName: name,
		Owner:        owner,
		Description:  desc,
	}
}

// TypeURL returns DetailResourceInfo.
func (ResourceInfo) TypeURL() string { return DetailResourceInfo }

func (d ResourceInfo) clone() Detail {
	d.Type = DetailResourceInfo
	return d
}

func (ResourceInfo) clientSafe() bool { return true }

// HelpLink describes a documentation or remediation URL.
type HelpLink struct {
	Description string `json:"description"`
	URL         string `json:"url"`
}

// NewHelpLink returns a HelpLink.
func NewHelpLink(description, url string) HelpLink {
	return HelpLink{Description: description, URL: url}
}

// Help provides documentation or remediation links for an error.
type Help struct {
	Type  string     `json:"@type"`
	Links []HelpLink `json:"links"`
}

// NewHelp returns a populated Help.
func NewHelp(links ...HelpLink) Help {
	return Help{
		Type:  DetailHelp,
		Links: cloneSlice(links),
	}
}

// TypeURL returns DetailHelp.
func (Help) TypeURL() string { return DetailHelp }

func (d Help) clone() Detail {
	d.Type = DetailHelp
	d.Links = cloneSlice(d.Links)
	return d
}

func (Help) clientSafe() bool { return true }

// LocalizedMessage provides a user-safe message for a BCP-47 locale. When used
// as a top-level detail its Type is stamped automatically; nested inside a
// FieldViolation it is emitted without "@type".
type LocalizedMessage struct {
	Type    string `json:"@type,omitempty"`
	Locale  string `json:"locale"`
	Message string `json:"message"`
}

// NewLocalizedMessage returns a LocalizedMessage for use as a top-level detail.
// To localize a single field, use FieldViolation.WithLocalizedMessage.
func NewLocalizedMessage(locale, message string) LocalizedMessage {
	return LocalizedMessage{
		Type:    DetailLocalizedMessage,
		Locale:  locale,
		Message: message,
	}
}

// TypeURL returns DetailLocalizedMessage.
func (LocalizedMessage) TypeURL() string { return DetailLocalizedMessage }

func (d LocalizedMessage) clone() Detail {
	d.Type = DetailLocalizedMessage
	return d
}

func (LocalizedMessage) clientSafe() bool { return true }

// cloneSlice returns a non-nil shallow copy of s so empty slices marshal as
// [] rather than null.
func cloneSlice[T any](s []T) []T {
	out := make([]T, len(s))
	copy(out, s)
	return out
}
