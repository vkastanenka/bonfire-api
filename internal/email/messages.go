package email

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	colorPrimary = "#5865f2"
	colorWarning = "#e0245e"
)

// message is the data rendered by templates/action.html.
type message struct {
	Subject     string
	Title       string
	Message     string
	Footer      string
	ActionText  string
	ActionLink  string // empty means no button
	Color       string
	RequestedAt string // empty means hidden
}

// SendRegister welcomes a new user and asks them to verify their email.
func (m *Mailer) SendRegister(ctx context.Context, emailAddress, username, token string, requestedAt time.Time) error {
	return m.send(ctx, emailAddress, message{
		Subject:     "Welcome to Bonfire! 🔥",
		Title:       fmt.Sprintf("Welcome to Bonfire, %s! 🔥", username),
		Message:     "We're excited to have you. Before you can start joining servers, you need to verify your email.",
		Footer:      "Welcome to the community!",
		ActionText:  "Verify Email",
		ActionLink:  m.link("/verify", token),
		Color:       colorPrimary,
		RequestedAt: formatTime(requestedAt),
	})
}

// SendResendVerification sends a new verification link.
func (m *Mailer) SendResendVerification(ctx context.Context, emailAddress, username, token string, requestedAt time.Time) error {
	return m.send(ctx, emailAddress, message{
		Subject:     "Verify your Bonfire email",
		Title:       "Verification Email Requested",
		Message:     fmt.Sprintf("Hi %s, use the button below to verify your email address and join the community.", username),
		Footer:      "If you did not request this email, you can safely ignore it.",
		ActionText:  "Verify Email",
		ActionLink:  m.link("/verify", token),
		Color:       colorPrimary,
		RequestedAt: formatTime(requestedAt),
	})
}

// SendPasswordReset sends a password reset link.
func (m *Mailer) SendPasswordReset(ctx context.Context, emailAddress, resetToken string, requestedAt time.Time) error {
	return m.send(ctx, emailAddress, message{
		Subject:     "Reset your Bonfire password",
		Title:       "Password Reset Request",
		Message:     "We received a request to reset your password.",
		Footer:      "If you did not request a password reset, you can safely ignore this email. Your password will remain unchanged.",
		ActionText:  "Reset Password",
		ActionLink:  m.link("/reset-password", resetToken),
		Color:       colorWarning,
		RequestedAt: formatTime(requestedAt),
	})
}

// SendEmailUpdateNotice warns the current address that a change was requested.
func (m *Mailer) SendEmailUpdateNotice(ctx context.Context, emailAddress, username, newEmail string, requestedAt time.Time) error {
	return m.send(ctx, emailAddress, message{
		Subject:     "Email change requested on your Bonfire account",
		Title:       "Email Change Requested",
		Message:     fmt.Sprintf("Hi %s, someone asked to change your account email to %s.", username, newEmail),
		Footer:      "If this wasn't you, change your password now.",
		RequestedAt: formatTime(requestedAt),
	})
}

// SendEmailUpdateConfirm asks the new address to confirm the change.
func (m *Mailer) SendEmailUpdateConfirm(ctx context.Context, emailAddress, username, token string, requestedAt time.Time) error {
	return m.send(ctx, emailAddress, message{
		Subject:     "Confirm your new Bonfire email",
		Title:       "Confirm Your New Email",
		Message:     fmt.Sprintf("Hi %s, confirm that you want to use this address for your Bonfire account.", username),
		Footer:      "If you did not request this email, you can safely ignore it.",
		ActionText:  "Confirm Email",
		ActionLink:  m.link("/confirm-email", token),
		Color:       colorPrimary,
		RequestedAt: formatTime(requestedAt),
	})
}

// link builds a frontend URL carrying token as a query parameter.
func (m *Mailer) link(path, token string) string {
	return strings.TrimRight(m.cfg.FrontendURL, "/") + path + "?token=" + url.QueryEscape(token)
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}

	return t.UTC().Format("January 2, 2006 at 15:04 UTC")
}
