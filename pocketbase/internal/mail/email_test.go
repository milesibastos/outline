package mail_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/mailer"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

const teamURL = "https://example.outline.dev"

var testConfig = mail.Config{
	URL:        "https://app.outline.dev",
	SecretKey:  "secret",
	LocalesDir: "../../../shared/i18n/locales",
}

// outbox collects the emails the app sends instead of sending them.
type outbox struct {
	mu   sync.Mutex
	sent []*mailer.Message
}

func (o *outbox) all() []*mailer.Message {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]*mailer.Message(nil), o.sent...)
}

// only returns the one email sent.
func (o *outbox) only(t *testing.T) *mailer.Message {
	t.Helper()
	sent := o.all()
	if len(sent) != 1 {
		t.Fatalf("expected one email, got %d", len(sent))
	}
	return sent[0]
}

// setup returns an app with SMTP configured whose emails are captured, and
// a mailer without a queue.
func setup(t *testing.T) (core.App, *mail.Mailer, *outbox) {
	t.Helper()
	app := testutil.App(t)
	settings := app.Settings()
	settings.SMTP.Enabled = true
	settings.SMTP.Host = "smtp.example.com"
	settings.Meta.SenderName = "Outline"
	settings.Meta.SenderAddress = "hello@example.com"
	if err := app.Save(settings); err != nil {
		t.Fatal(err)
	}
	box := &outbox{}
	app.OnMailerSend().BindFunc(func(e *core.MailerEvent) error {
		box.mu.Lock()
		defer box.mu.Unlock()
		box.sent = append(box.sent, e.Message)
		return nil
	})
	return app, mail.New(testConfig, nil), box
}

func send(t *testing.T, app core.App, m *mail.Mailer, tmpl mail.Template, notificationID string) {
	t.Helper()
	if err := m.SendNow(app, tmpl, notificationID); err != nil {
		t.Fatal(err)
	}
}

// testEmail is the TestEmail of BaseEmail.test.tsx.
type testEmail struct {
	mail.Recipient
	subject string
}

func (*testEmail) Category() mail.Category { return mail.CategoryNotification }

func (e *testEmail) Build(*mail.Context) (*mail.Content, error) {
	return &mail.Content{
		Subject: e.subject,
		Preview: "Test preview",
		Text:    "Test text",
		Body:    "Test body",
	}, nil
}

func notification(t *testing.T, app core.App, user *core.Record, data map[string]any) *core.Record {
	t.Helper()
	fields := map[string]any{"userId": user.Id, "actorId": user.Id, "teamId": user.GetString("teamId"), "event": "documents.update"}
	for k, v := range data {
		fields[k] = v
	}
	return testutil.Save(t, app, "notifications", fields)
}

// BaseEmail.test.tsx

func TestNotificationSentOnTimeIsNotAnnotated(t *testing.T) {
	app, m, box := setup(t)
	user := testutil.User(t, app, testutil.Team(t, app, "Acme"), "user@example.com", "member")
	n := notification(t, app, user, nil)

	send(t, app, m, &testEmail{Recipient: mail.Recipient{To: "user@example.com"}, subject: "Test subject"}, n.Id)

	msg := box.only(t)
	if msg.Subject != "Test subject" || msg.Text != "Test text" {
		t.Fatalf("unexpected email %q %q", msg.Subject, msg.Text)
	}
	if strings.Contains(msg.HTML, "This notification was delayed") {
		t.Fatal("expected no delay notice")
	}
}

func TestDelayedNotificationIsAnnotatedInTheBody(t *testing.T) {
	app, m, box := setup(t)
	user := testutil.User(t, app, testutil.Team(t, app, "Acme"), "user@example.com", "member")
	n := notification(t, app, user, nil)
	// An hour old.
	if _, err := app.DB().Update("notifications", dbx.Params{"createdAt": types.NowDateTime().Add(-time.Hour).String()}, dbx.HashExp{"id": n.Id}).Execute(); err != nil {
		t.Fatal(err)
	}

	send(t, app, m, &testEmail{Recipient: mail.Recipient{To: "user@example.com"}, subject: "Test subject"}, n.Id)

	msg := box.only(t)
	if msg.Subject != "Test subject" {
		t.Fatalf("expected the subject unchanged, got %q", msg.Subject)
	}
	if !strings.Contains(msg.Text, "This notification was delayed") || !strings.Contains(msg.Text, "Test text") {
		t.Fatalf("expected the notice in the text, got %q", msg.Text)
	}
	if !strings.Contains(msg.HTML, "This notification was delayed") {
		t.Fatal("expected the notice in the body")
	}
}

func TestViewedNotificationIsNotEmailedAndSentOneIsMarked(t *testing.T) {
	app, m, box := setup(t)
	user := testutil.User(t, app, testutil.Team(t, app, "Acme"), "user@example.com", "member")
	viewed := notification(t, app, user, map[string]any{"viewedAt": types.NowDateTime()})
	send(t, app, m, &testEmail{Recipient: mail.Recipient{To: "user@example.com"}, subject: "Viewed"}, viewed.Id)
	if len(box.all()) != 0 {
		t.Fatal("expected no email for a viewed notification")
	}

	doc := testutil.Save(t, app, "documents", map[string]any{"title": "Doc", "teamId": user.GetString("teamId"), "createdById": user.Id, "lastModifiedById": user.Id})
	n := notification(t, app, user, map[string]any{"documentId": doc.Id})
	send(t, app, m, &testEmail{Recipient: mail.Recipient{To: "user@example.com"}, subject: "Fresh"}, n.Id)
	msg := box.only(t)
	if got := msg.Headers["Message-ID"]; got != "<"+n.Id+"@outline.dev>" {
		t.Fatalf("unexpected Message-ID %q", got)
	}
	if got := msg.Headers["References"]; got != "<"+doc.Id+"-updates@outline.dev>" || msg.Headers["In-Reply-To"] != got {
		t.Fatalf("unexpected thread headers %v", msg.Headers)
	}
	if !strings.Contains(msg.HTML, `/api/notifications.pixel?token=`) {
		t.Fatal("expected the tracking pixel")
	}
	n, _ = app.FindRecordById("notifications", n.Id)
	if n.GetDateTime("emailedAt").IsZero() {
		t.Fatal("expected the notification marked emailed")
	}
}

// viewedWhileSendingEmail is opened in the app while it is being sent.
type viewedWhileSendingEmail struct{ testEmail }

func (e *viewedWhileSendingEmail) Build(c *mail.Context) (*mail.Content, error) {
	_, err := c.App.DB().Update("notifications", dbx.Params{"viewedAt": types.NowDateTime().String()}, dbx.HashExp{"id": c.Notification.Id}).Execute()
	if err != nil {
		return nil, err
	}
	return e.testEmail.Build(c)
}

func TestMarkingEmailedKeepsAViewDuringTheSend(t *testing.T) {
	app, m, box := setup(t)
	user := testutil.User(t, app, testutil.Team(t, app, "Acme"), "user@example.com", "member")
	n := notification(t, app, user, nil)

	send(t, app, m, &viewedWhileSendingEmail{testEmail{Recipient: mail.Recipient{To: "user@example.com"}, subject: "Racing"}}, n.Id)

	box.only(t)
	n, _ = app.FindRecordById("notifications", n.Id)
	if n.GetDateTime("emailedAt").IsZero() || n.GetDateTime("viewedAt").IsZero() {
		t.Fatalf("expected emailedAt set and viewedAt kept, got %v and %v", n.GetDateTime("emailedAt"), n.GetDateTime("viewedAt"))
	}
}

func TestNoAddressOrNoSMTPSendsNothing(t *testing.T) {
	app, m, box := setup(t)
	send(t, app, m, &testEmail{subject: "No address"}, "")
	if len(box.all()) != 0 {
		t.Fatal("expected no email without an address")
	}

	settings := app.Settings()
	settings.SMTP.Enabled = false
	if err := app.Save(settings); err != nil {
		t.Fatal(err)
	}
	mail.Use(app, m)
	if err := mail.Schedule(app, &testEmail{Recipient: mail.Recipient{To: "a@example.com"}}); err != nil {
		t.Fatal(err)
	}
	send(t, app, m, &testEmail{Recipient: mail.Recipient{To: "a@example.com"}}, "")
	if len(box.all()) != 0 {
		t.Fatal("expected no email without SMTP")
	}
}

// mailer.test.tsx

func TestDocumentHeadStylesAndEscaping(t *testing.T) {
	app, m, box := setup(t)
	send(t, app, m, &testEmail{Recipient: mail.Recipient{To: "user@example.com", Language: `en"><script>`}, subject: "<b>A&B</b>"}, "")
	html := box.only(t).HTML

	headStyles := "#__bodyTable__{font-family:-apple-system,BlinkMacSystemFont,Inter,'Segoe UI',Roboto,Oxygen,sans-serif;font-size:16px;line-height:1.5}@media (prefers-color-scheme:dark){.email-button{background:#fff!important;color:#000!important}}"
	for _, want := range []string{
		"<style type=\"text/css\">\n          " + headStyles + "\n",
		"<title>&lt;b&gt;A&amp;B&lt;/b&gt;</title>",
		`lang="en&#34;&gt;&lt;script&gt;"`,
		`<table role="presentation" border="0" cellSpacing="0" cellPadding="0" bgcolor="#FFFFFF" id="__bodyTable__"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("expected %q in\n%s", want, html)
		}
	}
}

func TestSenderReplyToAndLogo(t *testing.T) {
	app, _, box := setup(t)
	cfg := testConfig
	cfg.ReplyTo = "support@example.com"
	m := mail.New(cfg, nil)
	user := testutil.User(t, app, testutil.Team(t, app, "Acme"), "owner@example.com", "member")
	collection := testutil.Save(t, app, "collections", map[string]any{"name": "Handbook", "teamId": user.GetString("teamId"), "ownerIds": []string{user.Id}})

	send(t, app, m, &mail.CollectionOwnerAddedEmail{}, "") // no address
	email := &mail.CollectionOwnerAddedEmail{mail.CollectionAdded{
		Recipient: mail.Recipient{To: user.GetString("email")}, UserID: user.Id, CollectionID: collection.Id, ActorName: "Ada", TeamURL: teamURL,
	}}
	send(t, app, m, email, "")

	msg := box.only(t)
	if msg.From.Name != "Ada via Outline" || msg.From.Address != "hello@example.com" {
		t.Fatalf("unexpected sender %v", msg.From)
	}
	if msg.Headers["Reply-To"] != "support@example.com" {
		t.Fatalf("unexpected Reply-To %q", msg.Headers["Reply-To"])
	}
	if _, ok := msg.InlineAttachments["header-image"]; !ok || !strings.Contains(msg.HTML, `src="cid:header-image"`) {
		t.Fatal("expected the logo attached inline")
	}
	if msg.Subject != "Ada made you an owner of the “Handbook” collection" {
		t.Fatalf("unexpected subject %q", msg.Subject)
	}
}

// An actor's name cannot break the From header or show another address.
func TestSenderNameIsQuoted(t *testing.T) {
	app, m, box := setup(t)
	user := testutil.User(t, app, testutil.Team(t, app, "Acme"), "owner@example.com", "member")
	collection := testutil.Save(t, app, "collections", map[string]any{"name": "Handbook", "teamId": user.GetString("teamId"), "ownerIds": []string{user.Id}})

	for _, name := range []string{"Doe, Jane <ceo@example.com>", "José, Doe"} {
		send(t, app, m, &mail.CollectionOwnerAddedEmail{mail.CollectionAdded{
			Recipient: mail.Recipient{To: user.GetString("email")}, UserID: user.Id, CollectionID: collection.Id, ActorName: name, TeamURL: teamURL,
		}}, "")
	}

	sent := box.all()
	if got := sent[0].From.Name; got != `"Doe, Jane <ceo@example.com> via Outline"` {
		t.Errorf("unexpected quoted name %q", got)
	}
	if got := sent[1].From.Name; !strings.HasPrefix(got, "=?utf-8?b?") {
		t.Errorf("expected a base64 encoded name, got %q", got)
	}
}

// NotificationEmails.test.ts

func expectUnsubscribe(t *testing.T, msg *mailer.Message, eventType, userID string) {
	t.Helper()
	unsubscribe := msg.Headers["List-Unsubscribe"]
	if !strings.Contains(unsubscribe, "userId="+userID) || !strings.Contains(unsubscribe, "eventType="+eventType) {
		t.Fatalf("unexpected List-Unsubscribe %q", unsubscribe)
	}
	if msg.Headers["List-Unsubscribe-Post"] != "List-Unsubscribe=One-Click" {
		t.Fatal("expected one-click unsubscribe")
	}
	if !strings.Contains(msg.HTML, "Unsubscribe from these emails") {
		t.Fatal("expected the unsubscribe link in the footer")
	}
}

type fixture struct {
	app  core.App
	m    *mail.Mailer
	box  *outbox
	user *core.Record
	doc  *core.Record
}

func newFixture(t *testing.T, language string) fixture {
	app, m, box := setup(t)
	team := testutil.Team(t, app, "Acme")
	user := testutil.Save(t, app, "users", map[string]any{"name": "User", "email": "user@example.com", "teamId": team.Id, "role": "member", "language": language})
	doc := testutil.Save(t, app, "documents", map[string]any{"title": "Doc", "urlId": "abc123", "teamId": team.Id, "createdById": user.Id, "lastModifiedById": user.Id})
	return fixture{app, m, box, user, doc}
}

func TestDocumentSharedEmailUnsubscribe(t *testing.T) {
	f := newFixture(t, "")
	membership := testutil.Save(t, f.app, "user_permissions", map[string]any{"userId": f.user.Id, "documentId": f.doc.Id, "permission": "read", "createdById": f.user.Id})

	email := &mail.DocumentSharedEmail{MembershipID: membership.Id, DocumentAdded: mail.DocumentAdded{
		Recipient: mail.Recipient{To: f.user.GetString("email")}, UserID: f.user.Id, DocumentID: f.doc.Id, ActorName: "Actor", TeamURL: teamURL,
	}}
	send(t, f.app, f.m, email, "")

	msg := f.box.only(t)
	expectUnsubscribe(t, msg, "documents.add_user", f.user.Id)
	if !strings.Contains(msg.HTML, "Actor invited you to view the") {
		t.Fatalf("expected the permission in %s", msg.HTML)
	}
}

// Document.findByPk finds neither deleted documents nor templates.
func TestDocumentEmailsSkipDeletedDocumentsAndTemplates(t *testing.T) {
	for field, value := range map[string]any{"deletedAt": types.NowDateTime(), "template": true} {
		t.Run(field, func(t *testing.T) {
			f := newFixture(t, "")
			f.doc.Set(field, value)
			if err := f.app.Save(f.doc); err != nil {
				t.Fatal(err)
			}
			membership := testutil.Save(t, f.app, "user_permissions", map[string]any{"userId": f.user.Id, "documentId": f.doc.Id, "permission": "read", "createdById": f.user.Id})
			actor := testutil.User(t, f.app, mustTeam(t, f), "actor@example.com", "member")

			added := mail.DocumentAdded{Recipient: mail.Recipient{To: f.user.GetString("email")}, UserID: f.user.Id, DocumentID: f.doc.Id, ActorName: "Actor", TeamURL: teamURL}
			send(t, f.app, f.m, &mail.DocumentSharedEmail{MembershipID: membership.Id, DocumentAdded: added}, "")
			send(t, f.app, f.m, &mail.DocumentOwnerAddedEmail{added}, "")
			send(t, f.app, f.m, accessRequest(f, actor), "")
			if n := len(f.box.all()); n != 0 {
				t.Fatalf("expected no email, got %d", n)
			}
		})
	}
}

func TestCollectionSharedEmailUnsubscribe(t *testing.T) {
	f := newFixture(t, "")
	collection := testutil.Save(t, f.app, "collections", map[string]any{"name": "Handbook", "urlId": "hb1234", "teamId": f.user.GetString("teamId")})
	testutil.Save(t, f.app, "user_permissions", map[string]any{"userId": f.user.Id, "outlineCollectionId": collection.Id, "permission": "read", "createdById": f.user.Id})

	email := &mail.CollectionSharedEmail{mail.CollectionAdded{
		Recipient: mail.Recipient{To: f.user.GetString("email")}, UserID: f.user.Id, CollectionID: collection.Id, ActorName: "Actor", TeamURL: teamURL,
	}}
	send(t, f.app, f.m, email, "")

	expectUnsubscribe(t, f.box.only(t), "collections.add_user", f.user.Id)
}

func TestDocumentAccessRequestEmailUnsubscribe(t *testing.T) {
	f := newFixture(t, "")
	actor := testutil.User(t, f.app, mustTeam(t, f), "actor@example.com", "member")

	send(t, f.app, f.m, accessRequest(f, actor), "")

	msg := f.box.only(t)
	expectUnsubscribe(t, msg, "access_requests.create", f.user.Id)
	if !strings.Contains(msg.Text, teamURL+"/doc/doc-abc123") {
		t.Fatalf("expected the document link in %q", msg.Text)
	}
}

func TestInviteAcceptedEmail(t *testing.T) {
	f := newFixture(t, "")
	email := &mail.InviteAcceptedEmail{Recipient: mail.Recipient{To: f.user.GetString("email")}, InviterID: f.user.Id, InvitedName: "Invited", TeamURL: teamURL}
	send(t, f.app, f.m, email, "")
	expectUnsubscribe(t, f.box.only(t), "emails.invite_accepted", f.user.Id)

	// Not sent once the inviter unsubscribed.
	f.user.Set("notificationSettings", map[string]any{"emails.invite_accepted": false})
	if err := f.app.Save(f.user); err != nil {
		t.Fatal(err)
	}
	send(t, f.app, f.m, email, "")
	if len(f.box.all()) != 1 {
		t.Fatal("expected no email to an unsubscribed inviter")
	}
}

func TestLanguageAndDirection(t *testing.T) {
	for _, tc := range []struct{ language, lang, dir, align, subject string }{
		{"he_IL", "he-IL", "rtl", `align="right"`, "Actor מבקש גישה אל “Doc”"},
		{"en_US", "en-US", "ltr", `align="left"`, "Actor is requesting access to “Doc”"},
		{"pt_BR", "pt-BR", "ltr", `align="left"`, "Actor está solicitando acesso a “Doc”"},
	} {
		t.Run(tc.language, func(t *testing.T) {
			f := newFixture(t, tc.language)
			actor := testutil.User(t, f.app, mustTeam(t, f), "actor@example.com", "member")
			actor.Set("name", "Actor")
			if err := f.app.Save(actor); err != nil {
				t.Fatal(err)
			}

			send(t, f.app, f.m, accessRequest(f, actor), "")

			msg := f.box.only(t)
			for _, want := range []string{`lang="` + tc.lang + `"`, `dir="` + tc.dir + `"`, tc.align} {
				if !strings.Contains(msg.HTML, want) {
					t.Errorf("expected %s in the HTML", want)
				}
			}
			if msg.Subject != tc.subject {
				t.Errorf("unexpected subject %q", msg.Subject)
			}
		})
	}
}

func mustTeam(t *testing.T, f fixture) *core.Record {
	team, err := f.app.FindRecordById("teams", f.user.GetString("teamId"))
	if err != nil {
		t.Fatal(err)
	}
	return team
}

func accessRequest(f fixture, actor *core.Record) *mail.DocumentAccessRequestEmail {
	return &mail.DocumentAccessRequestEmail{
		Recipient: mail.Recipient{To: f.user.GetString("email"), Language: f.user.GetString("language")},
		UserID:    f.user.Id, DocumentID: f.doc.Id, ActorID: actor.Id, TeamURL: teamURL,
	}
}

// EmailTask

func TestScheduledEmailIsSentByTheQueue(t *testing.T) {
	app, _, box := setup(t)
	if err := mail.Schedule(app, &mail.WelcomeEmail{}); err == nil {
		t.Fatal("expected an error before the mailer is registered")
	}
	q := jobs.New(app, jobs.Config{PollInterval: 10 * time.Millisecond})
	mail.Use(app, mail.New(testConfig, q))
	if err := q.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.Stop)

	// A template EmailTask could not find is refused rather than queued.
	if err := mail.Schedule(app, &testEmail{Recipient: mail.Recipient{To: "user@example.com"}}); err == nil {
		t.Fatal("expected an error for an unregistered template")
	}

	if err := mail.Schedule(app, &mail.SigninEmail{
		Recipient: mail.Recipient{To: "user@example.com"}, Token: "tok", TeamURL: teamURL, Client: "web",
	}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for len(box.all()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	msg := box.only(t)
	if msg.Subject != "Magic Sign-in Link" || !strings.Contains(msg.Text, teamURL+"/auth/email.callback?token=tok&client=web") {
		t.Fatalf("unexpected email %q %q", msg.Subject, msg.Text)
	}
	if !strings.Contains(msg.HTML, `"@type":"ViewAction"`) {
		t.Fatal("expected the go-to action markup")
	}
}

// The templates that need no records render their subject, text and body.
func TestTemplatesRender(t *testing.T) {
	to := mail.Recipient{To: "user@example.com"}
	export := mail.Export{Recipient: to, UserID: "u1", TeamURL: teamURL}
	for _, tc := range []struct {
		email          mail.Template
		subject, text  string
		html           string
		unsubscribeFor string
	}{
		{&mail.SigninEmail{Recipient: to, VerificationCode: "123456", TeamURL: teamURL}, "Sign-in verification code", "Enter this verification code: 123456", "Sign-in Code", ""},
		{&mail.ConfirmUpdateEmail{Recipient: to, Code: "c0de", Previous: "old@example.com", TeamURL: teamURL}, "Your email update request", teamURL + "/api/users.updateEmail?code=c0de", "<strong>user@example.com</strong>.", ""},
		{&mail.EmailUpdatedEmail{Recipient: to, Email: "new@example.com", TeamName: "Acme", TeamURL: teamURL}, "Your account email was changed", "was changed to new@example.com", `<a href="` + teamURL + `">Acme</a>`, ""},
		{&mail.ConfirmUserDeleteEmail{Recipient: to, DeleteConfirmationCode: "ABC", TeamName: "Acme", TeamURL: teamURL}, "Your account deletion request", "Code: ABC", "letter-spacing:0.1em\">ABC</pre>", ""},
		{&mail.ConfirmTeamDeleteEmail{Recipient: to, DeleteConfirmationCode: "XYZ"}, "Your workspace deletion request", "Code: XYZ", "XYZ</pre>", ""},
		{&mail.WelcomeEmail{Recipient: to, Role: "member", TeamURL: teamURL}, "Welcome to Outline!", teamURL + "/home", "?ref=welcome-email", ""},
		{&mail.ShareSubscriptionConfirmEmail{Recipient: to, DocumentTitle: "<Doc>", ConfirmURL: teamURL + "/confirm"}, "Confirm your subscription", "Confirm Subscription: " + teamURL + "/confirm", "“&lt;Doc&gt;”", ""},
		{&mail.PasskeyCreatedEmail{Recipient: to, PasskeyName: "Laptop", TeamURL: teamURL}, "New passkey added to your Outline account", teamURL + "/settings/passkeys", "<strong>Laptop</strong>", ""},
		{&mail.WebhookDisabledEmail{Recipient: to, TeamURL: teamURL, WebhookName: "Hook"}, "Warning: Webhook disabled", "Webhook settings: " + teamURL + "/settings/webhooks", "Your webhook (Hook)", ""},
		{&mail.ExportSuccessEmail{ID: "op1", Export: export}, "Your requested export", "available to download for 15 days", "/api/fileOperations.redirect?id=op1", "emails.export_completed"},
		{&mail.ExportFailureEmail{export}, "Your requested export", "Sorry, your requested data export has failed.", "/settings/export", "emails.export_completed"},
	} {
		t.Run(fmt.Sprintf("%T", tc.email), func(t *testing.T) {
			app, m, box := setup(t)
			send(t, app, m, tc.email, "")
			msg := box.only(t)
			if msg.Subject != tc.subject {
				t.Errorf("subject %q, want %q", msg.Subject, tc.subject)
			}
			if !strings.Contains(msg.Text, tc.text) {
				t.Errorf("expected %q in the text %q", tc.text, msg.Text)
			}
			if !strings.Contains(msg.HTML, tc.html) {
				t.Errorf("expected %q in the HTML", tc.html)
			}
			if tc.unsubscribeFor != "" {
				expectUnsubscribe(t, msg, tc.unsubscribeFor, "u1")
			}
		})
	}

	// Guests get no welcome email.
	app, m, box := setup(t)
	send(t, app, m, &mail.WelcomeEmail{Recipient: to, Role: "guest"}, "")
	if len(box.all()) != 0 {
		t.Fatal("expected no welcome email to a guest")
	}
}

func TestInviteEmails(t *testing.T) {
	app, m, box := setup(t)
	invite := mail.Invite{Recipient: mail.Recipient{To: "new@example.com"}, ActorName: "Ada", ActorEmail: "ada@example.com", TeamName: "Acme", TeamURL: teamURL}
	send(t, app, m, &mail.InviteEmail{invite}, "")
	invite.ActorEmail = ""
	send(t, app, m, &mail.InviteReminderEmail{invite}, "")

	sent := box.all()
	if sent[0].Subject != "Ada invited you to join Acme’s workspace" || !strings.Contains(sent[0].Text, "Ada (ada@example.com) has invited you") {
		t.Fatalf("unexpected invite %q %q", sent[0].Subject, sent[0].Text)
	}
	if sent[1].Subject != "Reminder: Ada invited you to join Acme’s workspace" || !strings.Contains(sent[1].HTML, "?ref=invite-reminder-email") {
		t.Fatalf("unexpected reminder %q", sent[1].Subject)
	}
}
