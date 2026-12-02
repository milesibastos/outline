// Package mail sends Outline's emails through PocketBase's mailer.
//
// The Node server's SMTP_* variables are saved on PocketBase's mail settings
// when the server starts, so an existing deployment keeps its configuration
// and the PocketBase dashboard shows it.
//
// Emails are templates (ports of server/emails/templates) rendered to HTML
// and text in the recipient's language, and queued as EmailTask jobs, which
// retry a failed send. See Template and Schedule.
package mail

import (
	"bytes"
	"io"
	"maps"
	"net/mail"
	"os"
	"strconv"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/mailer"

	"github.com/milesibastos/outline/pocketbase/internal/jobs"
)

// Register saves the SMTP settings found in the environment when the server
// starts, and sends the emails scheduled with Schedule through the queue
// as EmailTask jobs.
func Register(app core.App, q *jobs.Queue) {
	app.Store().Set(storeKey, New(ConfigFromEnv(), q))
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		if err := ConfigureFromEnv(se.App, os.Getenv); err != nil {
			return err
		}
		return se.Next()
	})
}

// ConfigureFromEnv saves SMTP_HOST, SMTP_PORT, SMTP_USERNAME, SMTP_PASSWORD,
// SMTP_SECURE, SMTP_NAME and SMTP_FROM_EMAIL on PocketBase's mail settings.
// Without SMTP_HOST the settings are left as they are.
func ConfigureFromEnv(app core.App, getenv func(string) string) error {
	host := getenv("SMTP_HOST")
	if host == "" {
		if getenv("SMTP_SERVICE") != "" {
			app.Logger().Warn("SMTP_SERVICE is not supported; set SMTP_HOST and SMTP_PORT instead")
		}
		return nil
	}

	settings := app.Settings()
	smtp := settings.SMTP
	smtp.Enabled = true
	smtp.Host = host
	smtp.Username = getenv("SMTP_USERNAME")
	smtp.Password = getenv("SMTP_PASSWORD")
	smtp.LocalName = getenv("SMTP_NAME")
	// As in nodemailer, secure (the default) is TLS from the start;
	// otherwise STARTTLS is used when the server offers it.
	smtp.TLS = getenv("SMTP_SECURE") != "false"
	smtp.Port = 587
	if smtp.TLS {
		smtp.Port = 465
	}
	if port, err := strconv.Atoi(getenv("SMTP_PORT")); err == nil {
		smtp.Port = port
	}

	// The sender is SMTP_FROM_EMAIL, eg "Outline <wiki@acme.com>", named
	// after the app when it has no name of its own.
	meta := settings.Meta
	if name := getenv("APP_NAME"); name != "" {
		meta.SenderName = name
	}
	if from := getenv("SMTP_FROM_EMAIL"); from != "" {
		address, err := mail.ParseAddress(from)
		if err != nil {
			return err
		}
		meta.SenderAddress = address.Address
		if address.Name != "" {
			meta.SenderName = address.Name
		}
	}

	if smtp == settings.SMTP && meta == settings.Meta {
		return nil
	}
	settings.SMTP = smtp
	settings.Meta = meta
	return app.Save(settings)
}

// Enabled reports whether emails can be sent, Outline's EMAIL_ENABLED.
func Enabled(app core.App) bool {
	return app.Settings().SMTP.Enabled
}

// Message is an email to one person.
type Message struct {
	// From is the sender; the configured one when empty.
	From    mail.Address
	To      string
	ReplyTo string
	Subject string
	HTML    string
	Text    string
	Headers map[string]string
	// InlineAttachments are files the HTML shows, by Content-ID.
	InlineAttachments map[string][]byte
}

// Send sends the message.
func Send(app core.App, m Message) error {
	from := m.From
	if from.Address == "" {
		meta := app.Settings().Meta
		from = mail.Address{Name: meta.SenderName, Address: meta.SenderAddress}
	}
	headers := maps.Clone(m.Headers)
	if m.ReplyTo != "" {
		if headers == nil {
			headers = map[string]string{}
		}
		headers["Reply-To"] = m.ReplyTo
	}
	var inline map[string]io.Reader
	for name, data := range m.InlineAttachments {
		if inline == nil {
			inline = map[string]io.Reader{}
		}
		inline[name] = bytes.NewReader(data)
	}
	return app.NewMailClient().Send(&mailer.Message{
		From:              from,
		To:                []mail.Address{{Address: m.To}},
		Subject:           m.Subject,
		HTML:              m.HTML,
		Text:              m.Text,
		Headers:           headers,
		InlineAttachments: inline,
	})
}
