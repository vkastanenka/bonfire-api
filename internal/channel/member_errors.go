package channel

import "bonfire-api/internal/pkg/errs"

// ErrMemberOrMessageNotFound is returned when the caller isn't a member of the channel,
// or the message doesn't exist in it. One error avoids leaking which one failed.
func ErrMemberOrMessageNotFound() *errs.Error {
	return errs.NotFound("Channel member or message not found.").
		Reason("MEMBER_OR_MESSAGE_NOT_FOUND")
}
