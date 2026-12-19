package outbox

import (
	"bonfire-api/internal/errs"
	"errors"
	"fmt"
)

// Domain
var (
	// ErrMaxAttemptsInvalid: MaxAttempts was negative or above attemptsLimit.
	ErrMaxAttemptsInvalid = errs.Internal("OUTBOX_EVENT_MAX_ATTEMPTS_INVALID",
		fmt.Sprintf("Max attempts must be between 1 and %d.", maxAttemptsLimit))

	// ErrTypeInvalid: the event type was blank or too long.
	ErrTypeInvalid = errs.Internal("OUTBOX_EVENT_TYPE_INVALID",
		fmt.Sprintf("Event type must not be blank and must be at most %d characters.", maxTypeLen))

	// ErrTraceIDInvalid: a non-empty trace ID was too long.
	ErrTraceIDInvalid = errs.Internal("OUTBOX_EVENT_TRACE_ID_INVALID",
		fmt.Sprintf("Trace ID must be at most %d characters.", maxTraceIDLen))

	// ErrJSONMarshalFailed: the payload could not be serialized.
	ErrJSONMarshalFailed = errs.Internal("OUTBOX_EVENT_JSON_MARSHAL_FAILED", "Failed to marshal outbox event json payload.")

	// ErrPayloadEmpty: the payload serialized to {}, [] or null.
	ErrPayloadEmpty = errs.Internal("OUTBOX_EVENT_PAYLOAD_EMPTY", "Outbox event payload must not be empty.")

	// ErrPayloadTooLarge: the serialized payload exceeded maxPayloadBytes.
	ErrPayloadTooLarge = errs.Internal("OUTBOX_EVENT_PAYLOAD_TOO_LARGE",
		fmt.Sprintf("Outbox event payload must be at most %d bytes.", maxPayloadBytes))
)

// Database
var (
	// ErrCreateManyItemsTooLarge: more than maxCreateManyItems events were passed.
	ErrCreateManyItemsTooLarge = fmt.Errorf("outbox: cannot enqueue more than %d events at once", maxCreateManyItems)

	// ErrClaimPendingLimitTooLarge: the claim limit exceeded maxClaimLimit.
	ErrClaimPendingLimitTooLarge = fmt.Errorf("outbox: cannot claim more than %d events at once", maxClaimLimit)

	// ErrLeaseDurationInvalid: the lease duration was zero or negative.
	ErrLeaseDurationInvalid = errors.New("outbox: lease duration must be greater than zero")

	// ErrLeaseLost: the lease expired or another worker or attempt owns the event.
	ErrLeaseLost = errors.New("outbox: lease lost")

	// ErrReleaseManyTooLarge: more than maxClaimLimit leases were passed.
	ErrReleaseManyTooLarge = fmt.Errorf("outbox: cannot release more than %d leases at once", maxClaimLimit)

	// ErrLeaseWorkerMismatch: the leases belong to different workers.
	ErrLeaseWorkerMismatch = errors.New("outbox: leases belong to different workers")

	// ErrDeadLetterLimitTooLarge: the sweep limit exceeded maxClaimLimit.
	ErrDeadLetterLimitTooLarge = fmt.Errorf("outbox: cannot dead letter more than %d events at once", maxClaimLimit)

	// ErrRetentionInvalid: the retention was zero or negative.
	ErrRetentionInvalid = errors.New("outbox: retention must be greater than zero")

	// ErrDeleteLimitTooLarge: the delete limit exceeded maxClaimLimit.
	ErrDeleteLimitTooLarge = fmt.Errorf("outbox: cannot delete more than %d events at once", maxClaimLimit)
)

// Worker
var (

	// ErrFatal: a handler failure that must not be retried.
	ErrFatal = errors.New("outbox: fatal execution error")
)
