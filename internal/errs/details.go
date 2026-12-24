package errs

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Standard Google RPC error detail type URLs used for structured error payloads.
// https://github.com/googleapis/googleapis/blob/master/google/rpc/error_details.proto
const (
	typePrefix                = "type.googleapis.com/google.rpc."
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

// Detail represents additional information to be included with the error.
// Values are copied when attached to an Error to ensure immutability.
type Detail interface {
	TypeURL() string
	clone() Detail
	clientSafe() bool
	empty() bool
}

// Compile-time proof that every detail satisfies the sealed interface.
var (
	_ Detail = ErrorInfo{}
	_ Detail = RetryInfo{}
	_ Detail = DebugInfo{}
	_ Detail = QuotaFailure{}
	_ Detail = PreconditionFailure{}
	_ Detail = BadRequest{}
	_ Detail = RequestInfo{}
	_ Detail = ResourceInfo{}
	_ Detail = Help{}
	_ Detail = LocalizedMessage{}
)

// ErrorInfo describes the cause of the error with structured details.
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

func (ErrorInfo) TypeURL() string { return DetailErrorInfo }

func (d ErrorInfo) clone() Detail {
	d.Type = DetailErrorInfo
	d.Metadata = cloneMetadata(nil, d.Metadata)
	return d
}

func (ErrorInfo) clientSafe() bool { return true }
func (ErrorInfo) empty() bool      { return false }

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

func (RetryInfo) TypeURL() string { return DetailRetryInfo }

func (d RetryInfo) clone() Detail {
	d.Type = DetailRetryInfo
	return d
}

func (RetryInfo) clientSafe() bool { return true }
func (RetryInfo) empty() bool      { return false }

// DebugInfo holds debugging details and stack entries for an error. It is never
// sent to clients by Formatter.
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

func (DebugInfo) TypeURL() string { return DetailDebugInfo }

func (d DebugInfo) clone() Detail {
	d.Type = DetailDebugInfo
	d.StackEntries = slices.Clone(d.StackEntries)
	return d
}

func (DebugInfo) clientSafe() bool { return false }
func (DebugInfo) empty() bool      { return false }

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

func (QuotaFailure) TypeURL() string { return DetailQuotaFailure }

func (d QuotaFailure) clone() Detail {
	d.Type = DetailQuotaFailure
	d.Violations = cloneQuotaViolations(d.Violations)
	return d
}

func (QuotaFailure) clientSafe() bool { return true }
func (d QuotaFailure) empty() bool    { return len(d.Violations) == 0 }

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

// PreconditionFailure lists preconditions that failed for an operation.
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

func (PreconditionFailure) TypeURL() string { return DetailPreconditionFailure }

func (d PreconditionFailure) clone() Detail {
	d.Type = DetailPreconditionFailure
	d.Violations = cloneSlice(d.Violations)
	return d
}

func (PreconditionFailure) clientSafe() bool { return true }
func (d PreconditionFailure) empty() bool    { return len(d.Violations) == 0 }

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

// BadRequest lists field validation failures for an invalid request.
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

func (BadRequest) TypeURL() string { return DetailBadRequest }

func (d BadRequest) clone() Detail {
	d.Type = DetailBadRequest
	d.FieldViolations = cloneFieldViolations(d.FieldViolations)
	return d
}

func (BadRequest) clientSafe() bool { return true }
func (d BadRequest) empty() bool    { return len(d.FieldViolations) == 0 }

// RequestInfo carries request id and serving data.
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

func (RequestInfo) TypeURL() string { return DetailRequestInfo }

func (d RequestInfo) clone() Detail {
	d.Type = DetailRequestInfo
	return d
}

func (RequestInfo) clientSafe() bool { return true }
func (RequestInfo) empty() bool      { return false }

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

func (ResourceInfo) TypeURL() string { return DetailResourceInfo }

func (d ResourceInfo) clone() Detail {
	d.Type = DetailResourceInfo
	return d
}

func (ResourceInfo) clientSafe() bool { return true }
func (ResourceInfo) empty() bool      { return false }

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

func (Help) TypeURL() string { return DetailHelp }

func (d Help) clone() Detail {
	d.Type = DetailHelp
	d.Links = cloneSlice(d.Links)
	return d
}

func (Help) clientSafe() bool { return true }
func (d Help) empty() bool    { return len(d.Links) == 0 }

// LocalizedMessage provides a message for a specific locale. When used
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

func (LocalizedMessage) TypeURL() string { return DetailLocalizedMessage }

func (d LocalizedMessage) clone() Detail {
	d.Type = DetailLocalizedMessage
	return d
}

func (LocalizedMessage) clientSafe() bool { return true }
func (LocalizedMessage) empty() bool      { return false }

// cloneQuotaViolations returns a deep copy of vs. It never returns nil, so an
// empty list marshals as [] rather than null.
func cloneQuotaViolations(vs []QuotaViolation) []QuotaViolation {
	out := make([]QuotaViolation, len(vs))
	for i := range vs {
		out[i] = vs[i].clone()
	}
	return out
}

// cloneFieldViolations returns a deep copy of vs. It never returns nil, so an
// empty list marshals as [] rather than null.
func cloneFieldViolations(vs []FieldViolation) []FieldViolation {
	out := make([]FieldViolation, len(vs))
	for i := range vs {
		out[i] = vs[i].clone()
	}
	return out
}

// cloneSlice returns a non-nil shallow copy of s so empty slices marshal as
// [] rather than null.
func cloneSlice[T any](s []T) []T {
	out := make([]T, len(s))
	copy(out, s)
	return out
}

// formatDelay renders d as a proto3 JSON duration, such as "90s" or "1.5s".
// Negative durations render as "0s".
func formatDelay(d time.Duration) string {
	d = max(d, 0)
	s := strconv.FormatInt(int64(d/time.Second), 10)
	if nanos := d % time.Second; nanos != 0 {
		s += "." + strings.TrimRight(fmt.Sprintf("%09d", nanos), "0")
	}
	return s + "s"
}
