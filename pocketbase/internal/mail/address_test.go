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

	addr, err := mail.ParseMailbox("Company, Inc. <user@example.com>")
	if err != nil || addr.Name != "Company, Inc." || addr.Address != "user@example.com" {
		t.Fatalf("unexpected mailbox %+v, %v", addr, err)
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
}
