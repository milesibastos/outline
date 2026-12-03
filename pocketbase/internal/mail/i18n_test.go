package mail

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestTranslations(t *testing.T) {
	tr := newTranslations("../../../shared/i18n/locales")
	for _, tc := range []struct {
		locale, key string
		vars        []any
		want        string
	}{
		{"pt_BR", "Sign In", nil, "Entrar"},
		// A string missing from a language falls back to the default one,
		// then to the key; placeholders without a value stay.
		{"xx_XX", "Sign In", nil, "Sign In"},
		{"pt_BR", "No such {{ thing }}", nil, "No such {{ thing }}"},
		{"en_US", "{{ actorName }} {{ eventName }} a document", []any{"actorName", "Ada", "eventName", "updated", "count", 1}, "Ada updated a document"},
		{"en_US", "{{ count }} document starred", []any{"count", 2}, "2 documents starred"},
		{"../en_US", "Sign In", nil, "Sign In"},
	} {
		if got := tr.T(tc.locale, "en_US", tc.key, tc.vars...); got != tc.want {
			t.Errorf("T(%s, %q) = %q, want %q", tc.locale, tc.key, got, tc.want)
		}
	}
}

func TestLocales(t *testing.T) {
	if cldrToBCP47("en_US") != "en-US" {
		t.Fatal("unexpected locale conversion")
	}
	if !isRTL("he-IL") || !isRTL("fa_IR") || isRTL("en-US") || isRTL("") {
		t.Fatal("unexpected direction")
	}
}

// Every template the Node EmailTask knows that has a Go port decodes from
// its queued props.
func TestTemplatesAreRegistered(t *testing.T) {
	for _, name := range []string{
		"SigninEmail", "ConfirmUpdateEmail", "EmailUpdatedEmail", "ConfirmUserDeleteEmail", "ConfirmTeamDeleteEmail",
		"WelcomeEmail", "ShareSubscriptionConfirmEmail", "PasskeyCreatedEmail", "InviteEmail", "InviteReminderEmail",
		"InviteAcceptedEmail", "ExportSuccessEmail", "ExportFailureEmail", "WebhookDisabledEmail", "CollectionCreatedEmail",
		"CollectionOwnerAddedEmail", "CollectionSharedEmail", "DocumentAccessRequestEmail", "DocumentOwnerAddedEmail",
		"DocumentSharedEmail", "CommentCreatedEmail", "CommentMentionedEmail", "CommentResolvedEmail",
		"GroupCommentMentionedEmail", "DocumentMentionedEmail", "GroupDocumentMentionedEmail",
		"DocumentPublishedOrUpdatedEmail", "ShareDocumentUpdatedEmail",
	} {
		if _, ok := templates[name]; !ok {
			t.Errorf("%s is not registered", name)
		}
	}
	m := New(Config{}, nil)
	if err := m.perform(context.Background(), nil, taskProps{TemplateName: "NoSuchEmail"}); err == nil {
		t.Fatal("expected an error for an unknown template")
	}
}

func TestFindLocalesDirUnderWebRoot(t *testing.T) {
	root := t.TempDir()
	t.Setenv("WEB_ROOT", root)
	if got := findLocalesDir(); got != "" {
		t.Fatalf("no locales: got %q", got)
	}

	src := filepath.Join(root, "shared", "i18n", "locales")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := findLocalesDir(); got != src {
		t.Fatalf("sources: got %q, want %q", got, src)
	}

	// The build's copy wins, as in internal/web.
	build := filepath.Join(root, "build", "shared", "i18n", "locales")
	if err := os.MkdirAll(build, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := findLocalesDir(); got != build {
		t.Fatalf("build: got %q, want %q", got, build)
	}
}

func TestFindLocalesDirFallsBackToWorkingDirectory(t *testing.T) {
	t.Setenv("WEB_ROOT", t.TempDir())
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(filepath.Join("shared", "i18n", "locales"), 0o755); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.Abs(filepath.Join("shared", "i18n", "locales"))
	if err != nil {
		t.Fatal(err)
	}
	if got := findLocalesDir(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
