package errs

import (
	"regexp"
	"strconv"
	"time"
)

const (
	detailTypeURLPrefix = "type.googleapis.com/google.rpc."

	DetailErrorInfo    = detailTypeURLPrefix + "ErrorInfo"
	DetailRetryInfo    = detailTypeURLPrefix + "RetryInfo"
	DetailDebugInfo    = detailTypeURLPrefix + "DebugInfo"
	DetailBadRequest   = detailTypeURLPrefix + "BadRequest"
	DetailRequestInfo  = detailTypeURLPrefix + "RequestInfo"
	DetailResourceInfo = detailTypeURLPrefix + "ResourceInfo"
)

const (
	errorInfoReasonMaxLength  = 63
	errorInfoMetaKeyMaxLength = 64
)

var (
	errorInfoReasonRegex  = regexp.MustCompile(`^[A-Z][A-Z0-9_]+[A-Z0-9]$`)
	errorInfoMetaKeyRegex = regexp.MustCompile(`^[a-z][a-zA-Z0-9_-]+$`)
)

// Detail is implemented by all error detail payloads. TypeURL returns ""
// for a nil payload, which Error.Detail ignores.
// https://github.com/googleapis/googleapis/blob/master/google/rpc/error_details.proto
type Detail interface {
	TypeURL() string
}

// ErrorInfo identifies the reason and domain of an error.
type ErrorInfo struct {
	Type     string            `json:"@type"`
	Reason   string            `json:"reason"`
	Domain   string            `json:"domain"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

func (d *ErrorInfo) TypeURL() string {
	if d == nil {
		return ""
	}
	return d.Type
}

// NewErrorInfo builds an ErrorInfo. An empty domain uses the configured
// domain, an invalid reason becomes INTERNAL, and invalid metadata keys
// are dropped.
func NewErrorInfo(reason, domain string, metadata map[string]string) *ErrorInfo {
	if domain == "" {
		domain = getDomain()
	}
	if !isValidErrorInfoReason(reason) {
		reason = CodeInternal.Name()
	}

	var valid map[string]string
	for k, v := range metadata {
		if !isValidErrorInfoMetaKey(k) {
			continue
		}
		if valid == nil {
			valid = make(map[string]string, len(metadata))
		}
		valid[k] = v
	}

	return &ErrorInfo{
		Type:     DetailErrorInfo,
		Reason:   reason,
		Domain:   domain,
		Metadata: valid,
	}
}

func isValidErrorInfoReason(reason string) bool {
	return len(reason) <= errorInfoReasonMaxLength && errorInfoReasonRegex.MatchString(reason)
}

func isValidErrorInfoMetaKey(key string) bool {
	return len(key) <= errorInfoMetaKeyMaxLength && errorInfoMetaKeyRegex.MatchString(key)
}

// RetryInfo describes how long a client should wait before retrying.
type RetryInfo struct {
	Type       string `json:"@type"`
	RetryDelay string `json:"retryDelay"`
}

func (d *RetryInfo) TypeURL() string {
	if d == nil {
		return ""
	}
	return d.Type
}

// NewRetryInfo encodes delay in seconds, such as "90s" or "1.5s".
// It returns nil if delay <= 0.
func NewRetryInfo(delay time.Duration) *RetryInfo {
	if delay <= 0 {
		return nil
	}
	return &RetryInfo{
		Type:       DetailRetryInfo,
		RetryDelay: strconv.FormatFloat(delay.Seconds(), 'f', -1, 64) + "s",
	}
}

// Duration parses RetryDelay. It returns 0 if the value is invalid.
func (d *RetryInfo) Duration() time.Duration {
	if d == nil {
		return 0
	}
	delay, err := time.ParseDuration(d.RetryDelay)
	if err != nil {
		return 0
	}
	return delay
}

// DebugInfo holds debugging details. Never send it to clients.
type DebugInfo struct {
	Type         string   `json:"@type"`
	Detail       string   `json:"detail"`
	StackEntries []string `json:"stackEntries,omitempty"`
}

func (d *DebugInfo) TypeURL() string {
	if d == nil {
		return ""
	}
	return d.Type
}

// NewDebugInfo returns nil if detail is empty.
func NewDebugInfo(detail string, stackEntries ...string) *DebugInfo {
	if detail == "" {
		return nil
	}
	return &DebugInfo{
		Type:         DetailDebugInfo,
		Detail:       detail,
		StackEntries: stackEntries,
	}
}

// FieldViolation describes one invalid request field.
type FieldViolation struct {
	Field       string `json:"field"`
	Description string `json:"description"`
	Reason      string `json:"reason,omitempty"`
}

// NewFieldViolation returns nil if field or description is empty.
func NewFieldViolation(field, description, reason string) *FieldViolation {
	if field == "" || description == "" {
		return nil
	}
	return &FieldViolation{
		Field:       field,
		Description: description,
		Reason:      reason,
	}
}

// BadRequest lists the invalid fields in a request.
type BadRequest struct {
	Type            string           `json:"@type"`
	FieldViolations []FieldViolation `json:"fieldViolations,omitempty"`
}

func (d *BadRequest) TypeURL() string {
	if d == nil {
		return ""
	}
	return d.Type
}

// NewBadRequest returns nil if there are no violations.
func NewBadRequest(violations ...FieldViolation) *BadRequest {
	if len(violations) == 0 {
		return nil
	}
	return &BadRequest{
		Type:            DetailBadRequest,
		FieldViolations: violations,
	}
}

// RequestInfo carries request tracking data.
type RequestInfo struct {
	Type        string `json:"@type"`
	RequestID   string `json:"requestId"`
	ServingData string `json:"servingData,omitempty"`
}

func (d *RequestInfo) TypeURL() string {
	if d == nil {
		return ""
	}
	return d.Type
}

// NewRequestInfo returns nil if requestID is empty.
func NewRequestInfo(requestID, servingData string) *RequestInfo {
	if requestID == "" {
		return nil
	}
	return &RequestInfo{
		Type:        DetailRequestInfo,
		RequestID:   requestID,
		ServingData: servingData,
	}
}

// ResourceInfo describes the resource an operation failed on.
type ResourceInfo struct {
	Type         string `json:"@type"`
	ResourceType string `json:"resourceType"`
	ResourceName string `json:"resourceName"`
	Owner        string `json:"owner,omitempty"`
	Description  string `json:"description,omitempty"`
}

func (d *ResourceInfo) TypeURL() string {
	if d == nil {
		return ""
	}
	return d.Type
}

// NewResourceInfo returns nil if resourceType or resourceName is empty.
func NewResourceInfo(resourceType, resourceName, owner, description string) *ResourceInfo {
	if resourceType == "" || resourceName == "" {
		return nil
	}
	return &ResourceInfo{
		Type:         DetailResourceInfo,
		ResourceType: resourceType,
		ResourceName: resourceName,
		Owner:        owner,
		Description:  description,
	}
}
