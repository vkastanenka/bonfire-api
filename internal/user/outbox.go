package user

import (
	"context"
	"time"

	"bonfire-api/internal/outbox"
)

const (
	eventEmailUpdateRequestNoticeSent  = "user.email_update_request_notice_sent.v1"
	eventEmailUpdateRequestConfirmSent = "user.email_update_request_confirm_sent.v1"
	eventEmailUpdatedNoticeSent        = "user.email_updated_notice_sent.v1"
)

type eventEmailUpdateRequestNoticeSentPayload struct {
	To          string    `json:"to"`
	Username    string    `json:"username"`
	NewEmail    string    `json:"newEmail"`
	RequestedAt time.Time `json:"requestedAt"`
}

func newEventEmailUpdateRequestNoticeSentPayload(to, username, newEmail string, requestedAt time.Time) eventEmailUpdateRequestNoticeSentPayload {
	return eventEmailUpdateRequestNoticeSentPayload{
		To:          to,
		Username:    username,
		NewEmail:    newEmail,
		RequestedAt: requestedAt,
	}
}

func newEventEmailUpdateRequestNoticeSentHandler(mailer Mailer) outbox.Handler {
	return outbox.BindHandler(func(ctx context.Context, _ outbox.Metadata, p eventEmailUpdateRequestNoticeSentPayload) error {
		return mailer.SendEmailUpdateNotice(ctx, p.To, p.Username, p.NewEmail, p.RequestedAt)
	})
}

type eventEmailUpdateRequestConfirmSentPayload struct {
	To          string    `json:"to"`
	Username    string    `json:"username"`
	Token       string    `json:"token"`
	RequestedAt time.Time `json:"requestedAt"`
}

func newEventEmailUpdateRequestConfirmSentPayload(to, username, token string, requestedAt time.Time) eventEmailUpdateRequestConfirmSentPayload {
	return eventEmailUpdateRequestConfirmSentPayload{
		To:          to,
		Username:    username,
		Token:       token,
		RequestedAt: requestedAt,
	}
}

func newEventEmailUpdateRequestConfirmSentHandler(mailer Mailer) outbox.Handler {
	return outbox.BindHandler(func(ctx context.Context, _ outbox.Metadata, p eventEmailUpdateRequestConfirmSentPayload) error {
		return mailer.SendEmailUpdateConfirm(ctx, p.To, p.Username, p.Token, p.RequestedAt)
	})
}

func RegisterEvents(worker *outbox.Worker, mailer Mailer) {
	worker.RegisterHandler(eventEmailUpdateRequestNoticeSent, newEventEmailUpdateRequestNoticeSentHandler(mailer))
	worker.RegisterHandler(eventEmailUpdateRequestConfirmSent, newEventEmailUpdateRequestConfirmSentHandler(mailer))
}
