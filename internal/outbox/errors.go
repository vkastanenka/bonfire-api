package outbox

import (
	"errors"
	"fmt"

	"bonfire-api/internal/errs"
)

// Enqueuing errors.
var (
	// ErrTypeInvalid indicates a blank or overlong event type.
	ErrTypeInvalid = errs.Internal("OUTBOX_EVENT_TYPE_INVALID",
		fmt.Sprintf("Event type must not be blank and must be at most %d characters.", maxTypeLen))

	// ErrTraceIDInvalid indicates an overlong trace ID.
	ErrTraceIDInvalid = errs.Internal("OUTBOX_EVENT_TRACE_ID_INVALID",
		fmt.Sprintf("Trace ID must be at most %d characters.", maxTraceIDLen))

	// ErrMaxAttemptsInvalid indicates MaxAttempts is out of range.
	ErrMaxAttemptsInvalid = errs.Internal("OUTBOX_EVENT_MAX_ATTEMPTS_INVALID",
		fmt.Sprintf("Max attempts must be between 1 and %d.", maxAttemptsLimit))

	// ErrPayloadMarshalFailed indicates JSON marshaling failed.
	ErrPayloadMarshalFailed = errs.Internal("OUTBOX_EVENT_PAYLOAD_MARSHAL_FAILED",
		"Failed to marshal outbox event payload.")

	// ErrPayloadEmpty indicates a {}, [], or null payload.
	ErrPayloadEmpty = errs.Internal("OUTBOX_EVENT_PAYLOAD_EMPTY",
		"Outbox event payload must not be empty.")

	// ErrPayloadTooLarge indicates the payload exceeds maxPayloadBytes.
	ErrPayloadTooLarge = errs.Internal("OUTBOX_EVENT_PAYLOAD_TOO_LARGE",
		fmt.Sprintf("Outbox event payload must be at most %d bytes.", maxPayloadBytes))
)

// Repository errors.
var (
	// ErrCreateBatchTooLarge indicates batch exceeds maxCreateBatchItems.
	ErrCreateBatchTooLarge = fmt.Errorf("outbox: cannot enqueue more than %d events at once", maxCreateBatchItems)

	// ErrBatchTooLarge indicates limit or slice exceeds maxBatchSize.
	ErrBatchTooLarge = fmt.Errorf("outbox: batch size must be at most %d", maxBatchSize)

	// ErrLeaseDurationInvalid indicates a non-positive lease duration.
	ErrLeaseDurationInvalid = errors.New("outbox: lease duration must be greater than zero")

	// ErrRetentionInvalid indicates a non-positive retention duration.
	ErrRetentionInvalid = errors.New("outbox: retention must be greater than zero")

	// ErrLeaseWorkerMismatch indicates leases belong to different workers.
	ErrLeaseWorkerMismatch = errors.New("outbox: leases belong to different workers")
)

// Fencing errors.
var (
	// ErrLeaseLost indicates the fencing token no longer matches (reclaimed, dead-lettered, or finalized).
	ErrLeaseLost = errors.New("outbox: lease lost")
)

// Worker errors.
var (
	// ErrConfigInvalid indicates an invalid Config field for NewJanitor and NewWorker.
	ErrConfigInvalid = errors.New("outbox: invalid worker config")
)

// Handler errors.
var (
	// ErrFatal tells the worker to dead-letter immediately without retry.
	ErrFatal = errors.New("outbox: fatal execution error")

	// ErrInvalidHandlerPayload indicates payload decoding failed.
	ErrInvalidHandlerPayload = errors.New("outbox: invalid handler payload")
)
