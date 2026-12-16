package outbox

import (
	"bonfire-api/internal/errs"
	"errors"
)

var (
	ErrIDGenerateFailed  = errs.Internal("OUTBOX_EVENT_ID_GENERATE_FAILED", "Failed to generate outbox event ID.")
	ErrJSONMarshalFailed = errs.Internal("OUTBOX_EVENT_JSON_MARSHAL_FAILED", "Failed to marshal outbox event json payload.")
	ErrPayloadTooLarge   = errs.Internal("OUTBOX_EVENT_PAYLOAD_TOO_LARGE", "Outbox event payload exceeds the size limit.")
)

var (
	ErrNotFound          = errs.NotFound("OUTBOX_EVENT_NOT_FOUND", "Outbox event not found.")
	ErrLeaseLost         = errors.New("outbox: lease lost")
	ErrEventTypeRequired = errors.New("outbox: event type is required")
)
