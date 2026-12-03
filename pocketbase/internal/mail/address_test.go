package mail_test

import (
	"strings"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Ports the isMailboxAddress cases of server/utils/validators.test.ts.
// isDatabaseUrl validates DATABASE_URL, which PocketBase does not use.
func TestParseMailbox(t *testing.T) {
	valid := func(value string, want bool) func(t *testing.T) {
		return func(t *testing.T) {
			_, err := mail.ParseMailbox(value)
			if got := err == nil; got != want {
				t.Fatalf("ParseMailbox(%q): valid = %v, want %v (%v)", value, got, want, err)
			}
		}
	}
	t.Run("plain email addresses", func(t *testing.T) {
		t.Run("should accept a plain email address", valid("user@example.com", true))
		t.Run("should accept an email with IP domain", valid("user@192.168.1.1", true))
		t.Run("should reject an invalid email address", valid("notanemail", false))
		t.Run("should reject an email without domain", valid("user@", false))
		t.Run("should reject an email without a top-level domain", valid("user@localhost", false))
	})
	t.Run("mailbox format addresses", func(t *testing.T) {
		t.Run("should accept a simple mailbox format", valid("Outline <user@example.com>", true))
		t.Run("should accept a mailbox format with a period in the display name", valid("My App v1.0 <user@example.com>", true))
		t.Run("should accept a mailbox format with quoted display name containing a comma", valid(`"Company, Inc." <user@example.com>`, true))
		t.Run("should accept a mailbox format with a quoted display name", valid(`"Outline" <user@example.com>`, true))
		t.Run("should accept a mailbox format with an unquoted comma in the display name", valid("Company, Inc. <user@example.com>", true))
		t.Run("should reject multiple addresses", valid("user@example.com, other@example.com", false))
		t.Run("should reject multiple addresses in mailbox format", valid("user@example.com, Other <other@example.com>", false))
		t.Run("should reject a mailbox format with an empty email address", valid("Outline <>", false))
		t.Run("should reject a mailbox format with an invalid email address", valid("Outline <notanemail>", false))
	})
	t.Run("edge cases", func(t *testing.T) {
		t.Run("should reject an empty string", valid("", false))
		t.Run("should reject a string with only spaces", valid("   ", false))
		t.Run("should reject a group address", valid("Group: user@example.com;", false))
	})

	// Cases where net/mail and validator.js agree with Outline.
	t.Run("parity", func(t *testing.T) {
		t.Run("should accept a colon in a comment", valid("user@example.com (Support: team)", true))
		t.Run("should accept a bracketed IP domain", valid("Outline <user@[192.168.1.1]>", true))
		t.Run("should reject a bracketed non-IP domain", valid("user@[example.com]", false))
		t.Run("should reject a local part over 64 bytes", valid(strings.Repeat("a", 65)+"@example.com", false))
		t.Run("should reject a fullwidth domain", valid("user@\uff45xample.com", false))
	})

	for value, name := range map[string]string{
		"Company, Inc. <user@example.com>":             "Company, Inc.",
		"Société\u00a0Générale, SA <user@example.com>": "Société\u00a0Générale, SA",
		`Back\slash, Inc. <user@example.com>`:          `Back\slash, Inc.`,
	} {
		addr, err := mail.ParseMailbox(value)
		if err != nil || addr.Name != name || addr.Address != "user@example.com" {
			t.Errorf("ParseMailbox(%q) = %+v, %v; want name %q", value, addr, err, name)
		}
	}
}

// The SMTP settings take the sender's name from SMTP_FROM_EMAIL, and an
// invalid sender or reply-to address stops the server from starting, as
// Outline's env validation does.
func TestConfigureFromEnvMailboxes(t *testing.T) {
	app := testutil.App(t)
	env := func(vars map[string]string) func(string) string {
		return func(name string) string { return vars[name] }
	}
	err := mail.ConfigureFromEnv(app, env(map[string]string{"SMTP_HOST": "smtp.example.com", "SMTP_FROM_EMAIL": "Company, Inc. <wiki@example.com>"}))
	if meta := app.Settings().Meta; err != nil || meta.SenderName != "Company, Inc." || meta.SenderAddress != "wiki@example.com" {
		t.Fatalf("unexpected sender %q <%s>, %v", meta.SenderName, meta.SenderAddress, err)
	}
	for _, name := range []string{"SMTP_FROM_EMAIL", "SMTP_REPLY_EMAIL"} {
		err := mail.ConfigureFromEnv(app, env(map[string]string{"SMTP_HOST": "smtp.example.com", name: "a@example.com, b@example.com"}))
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: expected an error, got %v", name, err)
		}
	}

	// A display name with a comma is quoted in the Reply-To header, so that
	// mail clients read one address.
	t.Setenv("SMTP_REPLY_EMAIL", "Company, Inc. <reply@example.com>")
	if got := mail.ConfigFromEnv().ReplyTo; got != `"Company, Inc." <reply@example.com>` {
		t.Errorf("unexpected Reply-To %q", got)
	}

	// Emails use the reply-to address when SMTP is set up in the dashboard.
	err = mail.ConfigureFromEnv(app, env(map[string]string{"SMTP_REPLY_EMAIL": "a@example.com, b@example.com"}))
	if err == nil || !strings.Contains(err.Error(), "SMTP_REPLY_EMAIL") {
		t.Errorf("SMTP_REPLY_EMAIL without SMTP_HOST: expected an error, got %v", err)
	}
}
