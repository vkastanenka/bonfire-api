// Package email renders and sends Bonfire's transactional emails through Resend.
package email

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"log/slog"
	"time"

	"github.com/resend/resend-go/v3"
)

//go:embed templates/*.html
var templateFS embed.FS

// sendTimeout bounds one call to Resend. A shorter deadline on the caller's
// context still wins.
const sendTimeout = 10 * time.Second

// Config holds the mailer settings.
type Config struct {
	ResendAPIKey string
	FromAddress  string
	FrontendURL  string
	// OverrideTo, when set, receives every email instead of the real recipient.
	OverrideTo string
}

// Mailer sends transactional emails. It is safe for concurrent use.
type Mailer struct {
	client *resend.Client
	cfg    Config
	tmpl   *template.Template
}

// NewMailer constructs a Mailer. It panics if the embedded template is invalid.
func NewMailer(cfg Config) *Mailer {
	if cfg.OverrideTo != "" {
		slog.Info("email: sandbox mode", "override_to", cfg.OverrideTo)
	} else {
		slog.Info("email: production mode")
	}

	return &Mailer{
		client: resend.NewClient(cfg.ResendAPIKey),
		cfg:    cfg,
		tmpl:   template.Must(template.ParseFS(templateFS, "templates/*.html")),
	}
}

// send renders the message and hands it to Resend.
//
// The idempotency key is derived from the rendered email, so a retried outbox
// event produces the same key and Resend does not deliver it twice (Resend keeps
// keys for 24 hours). Messages must therefore be built only from their
// arguments: adding the current time or a random value would defeat this.
func (m *Mailer) send(ctx context.Context, recipient string, msg message) error {
	if m.cfg.OverrideTo != "" {
		recipient = m.cfg.OverrideTo
	}

	var body bytes.Buffer
	if err := m.tmpl.ExecuteTemplate(&body, "action.html", msg); err != nil {
		return fmt.Errorf("email: render %q: %w", msg.Subject, err)
	}

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	resp, err := m.client.Emails.SendWithOptions(ctx, &resend.SendEmailRequest{
		From:    m.cfg.FromAddress,
		To:      []string{recipient},
		Subject: msg.Subject,
		Html:    body.String(),
	}, &resend.SendEmailOptions{
		IdempotencyKey: idempotencyKey(recipient, msg.Subject, body.String()),
	})
	if err != nil {
		return fmt.Errorf("email: send %q: %w", msg.Subject, err)
	}

	slog.InfoContext(ctx, "email sent", "subject", msg.Subject, "resend_id", resp.Id)

	return nil
}

/*
TODO:
In your email handler (adapt to your mailer; Resend accepts an Idempotency-Key on send, so check the SDK for the option name):

go
info, _ := outbox.EventInfoFrom(ctx)
// Same key on every retry => the provider dedupes a re-run.
err := mailer.Send(ctx, msg, idempotencyKey(info.ID))
*/

func idempotencyKey(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s", len(p), p)
	}

	return hex.EncodeToString(h.Sum(nil))
}
