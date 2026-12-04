package mail_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// contentFixture is a team with a shared collection and a document, and a
// mailer that renders content with the stub.
type contentFixture struct {
	app        core.App
	m          *mail.Mailer
	box        *outbox
	stub       *content.Stub
	team       *core.Record
	actor      *core.Record
	recipient  *core.Record
	collection *core.Record
	doc        *core.Record
	revisions  int
}

func newContentFixture(t *testing.T) *contentFixture {
	t.Helper()
	app, m, box := setup(t)
	f := &contentFixture{app: app, m: m, box: box, stub: &content.Stub{}}
	m.SetPreviews(mail.Previews{Content: f.stub, SignURL: func(key string, _ time.Duration) (string, error) {
		return "https://files.example.com/" + key + "?signed", nil
	}})
	f.team = testutil.Team(t, app, "Acme")
	f.actor = f.user(t, "User 1")
	f.recipient = f.user(t, "Recipient")
	f.collection = testutil.Collection(t, app, f.actor, "Handbook", "read_write")
	f.doc = testutil.Document(t, app, f.collection, f.actor, "Doc", map[string]any{
		"urlId": "abc123", "lastModifiedById": f.actor.Id, "content": doc("First paragraph"),
	})
	return f
}

func (f *contentFixture) user(t *testing.T, name string) *core.Record {
	t.Helper()
	email := strings.ToLower(strings.ReplaceAll(name, " ", ".")) + "@example.com"
	return testutil.Save(t, f.app, "users", map[string]any{"name": name, "email": email, "teamId": f.team.Id, "role": "member"})
}

// revision saves a revision of the document by the actor, a second after
// the one before.
func (f *contentFixture) revision(t *testing.T, data string, collaborators ...string) *core.Record {
	t.Helper()
	f.revisions++
	rev := testutil.Save(t, f.app, "revisions", map[string]any{
		"documentId": f.doc.Id, "userId": f.actor.Id, "title": "Doc", "content": data,
		"collaboratorIds": append([]string{f.actor.Id}, collaborators...),
	})
	at := types.NowDateTime().Add(time.Duration(f.revisions) * time.Second)
	if _, err := f.app.DB().Update("revisions", dbx.Params{"createdAt": at.String()}, dbx.HashExp{"id": rev.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	rev.SetRaw("createdAt", at)
	return rev
}

func (f *contentFixture) to() mail.Recipient {
	return mail.Recipient{To: f.recipient.GetString("email")}
}

// doc is ProseMirror content with a paragraph of each text.
func doc(texts ...string) string {
	paragraphs := make([]map[string]any, len(texts))
	for i, text := range texts {
		paragraphs[i] = map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": text}}}
	}
	data, _ := json.Marshal(map[string]any{"type": "doc", "content": paragraphs})
	return string(data)
}

// DocumentPublishedOrUpdatedEmail.test.ts

func (f *contentFixture) published(t *testing.T, eventType, revisionID string, withActorID bool) *mail.DocumentPublishedOrUpdatedEmail {
	t.Helper()
	e := &mail.DocumentPublishedOrUpdatedEmail{
		Recipient: f.to(), UserID: f.recipient.Id, EventType: eventType, RevisionID: revisionID,
		DocumentID: f.doc.Id, TeamURL: teamURL, ActorName: f.actor.GetString("name"),
	}
	if withActorID {
		e.ActorID = f.actor.Id
	}
	return e
}

// sendUpdate sends the email of a revision with collaboratorCount
// collaborators, the actor first.
func sendUpdate(t *testing.T, eventType string, collaboratorCount int, withActorID bool) *contentFixture {
	t.Helper()
	f := newContentFixture(t)
	var others []string
	for i := 2; i <= collaboratorCount; i++ {
		others = append(others, f.user(t, fmt.Sprintf("User %d", i)).Id)
	}
	rev := f.revision(t, doc("First paragraph"), others...)
	send(t, f.app, f.m, f.published(t, eventType, rev.Id, withActorID), "")
	return f
}

func TestPublishedOrUpdatedNamesTheOnlyCollaborator(t *testing.T) {
	msg := sendUpdate(t, mail.EventUpdateDocument, 1, true).box.only(t)
	if !strings.Contains(msg.HTML, "User 1 updated a document") || !strings.Contains(msg.Text, "User 1 updated the document") {
		t.Fatalf("unexpected email %q", msg.Text)
	}
}

func TestPublishedOrUpdatedListsEveryCollaborator(t *testing.T) {
	msg := sendUpdate(t, mail.EventUpdateDocument, 3, true).box.only(t)
	if !strings.Contains(msg.HTML, "User 1, User 2, and User 3 updated a document") {
		t.Fatal("expected every collaborator in the preview")
	}
	if !strings.Contains(msg.Text, "User 1, User 2, and User 3 updated the") {
		t.Fatalf("expected every collaborator in %q", msg.Text)
	}
}

func TestPublishedOrUpdatedIsSentFromTheActorOnly(t *testing.T) {
	msg := sendUpdate(t, mail.EventUpdateDocument, 2, true).box.only(t)
	if msg.From.Name != "User 1 via Outline" {
		t.Fatalf("unexpected sender %q", msg.From.Name)
	}
}

func TestPublishedNamesOnlyTheActor(t *testing.T) {
	msg := sendUpdate(t, mail.EventPublishDocument, 2, true).box.only(t)
	if !strings.Contains(msg.HTML, "User 1 published a document") {
		t.Fatal("expected only the actor")
	}
}

func TestUpdatedNamesOnlyTheActorWithoutActorID(t *testing.T) {
	msg := sendUpdate(t, mail.EventUpdateDocument, 2, false).box.only(t)
	if !strings.Contains(msg.HTML, "User 1 updated a document") {
		t.Fatal("expected only the actor")
	}
}

// The preview's content (the first three blocks, absolute links) is tested
// in server/sidecar/emails.test.ts.
func TestPublishedIncludesAPreview(t *testing.T) {
	f := newContentFixture(t)
	send(t, f.app, f.m, f.published(t, mail.EventPublishDocument, "", true), "")

	msg := f.box.only(t)
	if !strings.Contains(msg.HTML, `class="content-diff"><div><p>First paragraph</p></div></div>`) {
		t.Fatalf("expected the preview in %s", msg.HTML)
	}
	if len(f.stub.Snippets) != 1 || f.stub.Snippets[0].Kind != content.SnippetLeading || f.stub.Snippets[0].BaseURL != teamURL {
		t.Fatalf("unexpected snippets %+v", f.stub.Snippets)
	}
	if !strings.Contains(msg.HTML, "Unsubscribe from this doc") || !strings.Contains(msg.HTML, "/api/subscriptions.delete?") {
		t.Fatal("expected the document's unsubscribe link")
	}
}

func TestPublishedWithoutPreviewWhenDisabled(t *testing.T) {
	f := newContentFixture(t)
	testutil.Set(t, f.app, f.team, "preferences", map[string]any{"previewsInEmails": false})
	send(t, f.app, f.m, f.published(t, mail.EventPublishDocument, "", true), "")

	if strings.Contains(f.box.only(t).HTML, "First paragraph") || len(f.stub.Snippets) != 0 {
		t.Fatal("expected no preview")
	}
}

func TestPublishedNotSentWhenTheRecipientCannotRead(t *testing.T) {
	f := newContentFixture(t)
	private := testutil.Collection(t, f.app, f.actor, "Private", "")
	testutil.Set(t, f.app, f.doc, "outlineCollectionId", private.Id)
	send(t, f.app, f.m, f.published(t, mail.EventPublishDocument, "", true), "")

	if n := len(f.box.all()); n != 0 {
		t.Fatalf("expected no email, got %d", n)
	}
}

// The changes of a revision are rendered once for every recipient.
func TestUpdatedShowsTheChangesOnce(t *testing.T) {
	f := newContentFixture(t)
	f.revision(t, doc("Old"))
	rev := f.revision(t, doc("New text"))
	email := f.published(t, mail.EventUpdateDocument, rev.Id, true)
	send(t, f.app, f.m, email, "")
	send(t, f.app, f.m, email, "")

	for _, msg := range f.box.all() {
		if !strings.Contains(msg.HTML, "<p>New text</p>") {
			t.Fatal("expected the changes")
		}
	}
	if len(f.stub.Snippets) != 1 || f.stub.Snippets[0].Kind != content.SnippetDiff || !strings.Contains(string(f.stub.Snippets[0].Before), "Old") {
		t.Fatalf("expected one diff from the revision before, got %+v", f.stub.Snippets)
	}
}

// NotificationEmails.test.ts

func (f *contentFixture) mention(revisionID string) mail.DocumentMention {
	return mail.DocumentMention{
		Recipient: f.to(), UserID: f.recipient.Id, DocumentID: f.doc.Id, RevisionID: revisionID,
		ActorName: "Actor", TeamURL: teamURL,
	}
}

func TestDocumentMentionedEmailUnsubscribe(t *testing.T) {
	f := newContentFixture(t)
	send(t, f.app, f.m, &mail.DocumentMentionedEmail{f.mention("")}, "")

	msg := f.box.only(t)
	expectUnsubscribe(t, msg, "documents.mentioned", f.recipient.Id)
	for _, want := range []string{`lang="en-US"`, `dir="ltr"`, `align="left"`} {
		if !strings.Contains(msg.HTML, want) {
			t.Errorf("expected %s in the HTML", want)
		}
	}
	if msg.Subject != "Mentioned you in “Doc”" || !strings.Contains(msg.Text, "You were mentioned\n\nActor mentioned you in the document “Doc”.") {
		t.Fatalf("unexpected email %q %q", msg.Subject, msg.Text)
	}
}

func TestGroupDocumentMentionedEmailUnsubscribe(t *testing.T) {
	f := newContentFixture(t)
	group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Design", "teamId": f.team.Id, "createdById": f.actor.Id})
	send(t, f.app, f.m, &mail.GroupDocumentMentionedEmail{DocumentMention: f.mention(""), GroupID: group.Id}, "")

	msg := f.box.only(t)
	expectUnsubscribe(t, msg, "documents.group_mentioned", f.recipient.Id)
	if msg.Subject != "The Design group was mentioned in “Doc”" {
		t.Fatalf("unexpected subject %q", msg.Subject)
	}
	if f.stub.Snippets[0].Mention == nil || *f.stub.Snippets[0].Mention != (content.MentionFilter{Type: "group", ModelID: group.Id}) {
		t.Fatalf("unexpected mention filter %+v", f.stub.Snippets[0].Mention)
	}
}

// The snippet of a mention in a revision is looked for among the mentions
// the revision before did not have.
func TestDocumentMentionedInARevision(t *testing.T) {
	f := newContentFixture(t)
	f.revision(t, doc("Before"))
	rev := f.revision(t, doc("After"))
	send(t, f.app, f.m, &mail.DocumentMentionedEmail{f.mention(rev.Id)}, "")

	s := f.stub.Snippets[0]
	if s.Kind != content.SnippetMention || !strings.Contains(string(s.Content), "After") || !strings.Contains(string(s.Before), "Before") {
		t.Fatalf("unexpected snippet %+v", s)
	}
	if *s.Mention != (content.MentionFilter{Type: "user", ModelID: f.recipient.Id}) {
		t.Fatalf("unexpected mention filter %+v", s.Mention)
	}

	// A revision that is gone sends nothing.
	send(t, f.app, f.m, &mail.DocumentMentionedEmail{f.mention("00000000-0000-4000-8000-000000000000")}, "")
	if len(f.box.all()) != 1 {
		t.Fatal("expected no email for a missing revision")
	}
}

// Comments

func (f *contentFixture) comment(t *testing.T, data string, parentID string) *core.Record {
	t.Helper()
	return testutil.Save(t, f.app, "comments", map[string]any{
		"documentId": f.doc.Id, "createdById": f.actor.Id, "data": data, "parentCommentId": parentID,
	})
}

func (f *contentFixture) commentEmail(commentID string) mail.CommentEmail {
	return mail.CommentEmail{
		Recipient: f.to(), UserID: f.recipient.Id, DocumentID: f.doc.Id, ActorName: "Actor",
		CommentID: commentID, TeamURL: teamURL,
	}
}

func TestCommentCreatedEmail(t *testing.T) {
	f := newContentFixture(t)
	long := strings.Repeat("a", 60)
	parent := f.comment(t, doc(long), "")
	reply := f.comment(t, doc("A reply"), parent.Id)

	send(t, f.app, f.m, &mail.CommentCreatedEmail{f.commentEmail(parent.Id)}, "")
	send(t, f.app, f.m, &mail.CommentCreatedEmail{f.commentEmail(reply.Id)}, "")

	sent := f.box.all()
	if want := "New comment on “Doc” – " + strings.Repeat("a", 50) + "…"; sent[0].Subject != want {
		t.Fatalf("subject %q, want %q", sent[0].Subject, want)
	}
	link := teamURL + "/doc/doc-abc123?commentId=" + parent.Id
	if sent[0].Text != "\nActor commented on “Doc” in the Handbook collection.\n\nOpen Thread: "+link+"\n" {
		t.Fatalf("unexpected text %q", sent[0].Text)
	}
	if !strings.Contains(sent[0].HTML, `Actor commented on <a href="`+link+`&amp;ref=notification-email">Doc</a> in the Handbook collection.`) {
		t.Fatalf("unexpected body %s", sent[0].HTML)
	}
	if !strings.Contains(sent[0].HTML, "Unsubscribe from this doc") {
		t.Fatal("expected the document's unsubscribe link")
	}

	// A reply quotes the thread's first comment.
	if !strings.HasPrefix(sent[1].Subject, "Re: New comment on “Doc” – aaa") || !strings.Contains(sent[1].Text, "Actor replied to a thread in “Doc”") {
		t.Fatalf("unexpected reply %q %q", sent[1].Subject, sent[1].Text)
	}
	if !strings.Contains(sent[1].HTML, "<p>A reply</p>") {
		t.Fatal("expected the comment's content")
	}

	// The line breaks of a quoted comment are spaces in the subject, as
	// nodemailer writes them, rather than dropped by the SMTP client.
	paragraphs := f.comment(t, doc("First", "Second"), "")
	send(t, f.app, f.m, &mail.CommentCreatedEmail{f.commentEmail(paragraphs.Id)}, "")
	if subject := f.box.all()[2].Subject; subject != "New comment on “Doc” – First  Second" {
		t.Fatalf("unexpected subject %q", subject)
	}
}

func TestCommentEmailsNeedingACollection(t *testing.T) {
	f := newContentFixture(t)
	c := f.comment(t, doc("Hi"), "")
	group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Design", "teamId": f.team.Id, "createdById": f.actor.Id})
	emails := []mail.Template{
		&mail.CommentMentionedEmail{f.commentEmail(c.Id)},
		&mail.CommentResolvedEmail{f.commentEmail(c.Id)},
		&mail.GroupCommentMentionedEmail{CommentEmail: f.commentEmail(c.Id), GroupID: group.Id},
	}
	for _, e := range emails {
		send(t, f.app, f.m, e, "")
	}
	sent := f.box.all()
	if len(sent) != 3 {
		t.Fatalf("expected three emails, got %d", len(sent))
	}
	link := teamURL + "/doc/doc-abc123?commentId=" + c.Id
	for i, want := range []struct{ subject, text, unsubscribe string }{
		{"Mentioned you in “Doc”", "\nActor mentioned you in a comment on “Doc” in the Handbook collection.\n\nOpen Thread: " + link + "\n", "comments.mentioned"},
		{"Resolved a comment thread in “Doc”", "Actor resolved a comment thread on “Doc” in the Handbook collection.\n\nOpen Thread: " + link, "comments.resolve"},
		{"The Design group was mentioned in “Doc”", "\nActor mentioned the “Design” group in a comment on “Doc” in the Handbook collection.\n\nOpen Thread: " + link + "\n", "comments.group_mentioned"},
	} {
		if sent[i].Subject != want.subject || sent[i].Text != want.text {
			t.Errorf("unexpected email %q %q", sent[i].Subject, sent[i].Text)
		}
		expectUnsubscribe(t, sent[i], want.unsubscribe, f.recipient.Id)
	}

	// Without a collection, they are not sent.
	testutil.Set(t, f.app, f.doc, "outlineCollectionId", "")
	for _, e := range emails {
		send(t, f.app, f.m, e, "")
	}
	if len(f.box.all()) != 3 {
		t.Fatal("expected no email for a document outside a collection")
	}
}

// Mentions are named as the users are now, and attachments link to signed
// URLs.
func TestCommentContentMentionsAndAttachments(t *testing.T) {
	f := newContentFixture(t)
	attachment := testutil.Save(t, f.app, "attachments", map[string]any{
		"teamId": f.team.Id, "userId": f.actor.Id, "key": "uploads/image.png", "contentType": "image/png",
	})
	data, _ := json.Marshal(map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": []any{
		map[string]any{"type": "mention", "attrs": map[string]any{"type": "user", "modelId": f.recipient.Id, "label": "old name", "id": "m1"}},
		map[string]any{"type": "mention", "attrs": map[string]any{"type": "user", "modelId": "gone", "label": "someone", "id": "m2"}},
		map[string]any{"type": "text", "text": "see /api/attachments.redirect?id=" + attachment.Id},
	}}}})
	c := f.comment(t, string(data), "")

	send(t, f.app, f.m, &mail.CommentMentionedEmail{f.commentEmail(c.Id)}, "")

	sent := string(f.stub.Snippets[0].Content)
	if !strings.Contains(sent, `"label":"Recipient"`) || !strings.Contains(sent, `"label":"Unknown"`) {
		t.Fatalf("expected the mentions renamed in %s", sent)
	}
	if !strings.Contains(f.box.only(t).HTML, "see https://files.example.com/uploads/image.png?signed") {
		t.Fatal("expected the attachment's signed URL")
	}
}

// Public shares

func TestShareDocumentUpdatedEmail(t *testing.T) {
	f := newContentFixture(t)
	share := testutil.Save(t, f.app, "shares", map[string]any{"teamId": f.team.Id, "documentId": f.doc.Id, "userId": f.actor.Id, "published": true})
	sub := testutil.Save(t, f.app, "share_subscriptions", map[string]any{
		"shareId": share.Id, "documentId": f.doc.Id, "email": "reader@example.com", "secret": "s3cret",
	})
	f.revision(t, doc("Old"))
	rev := f.revision(t, doc("Changed"))
	email := &mail.ShareDocumentUpdatedEmail{
		Recipient: mail.Recipient{To: "reader@example.com"}, ShareSubscriptionID: sub.Id,
		DocumentTitle: "Doc", ShareURL: teamURL + "/s/abc", RevisionID: rev.Id,
	}

	// Not until the subscription is confirmed.
	send(t, f.app, f.m, email, "")
	if len(f.box.all()) != 0 {
		t.Fatal("expected no email to an unconfirmed subscription")
	}

	testutil.Set(t, f.app, sub, "confirmedAt", types.NowDateTime())
	send(t, f.app, f.m, email, "")
	msg := f.box.only(t)
	token := urls.ShareSubscriptionToken(sub.GetString("shareId"), sub.GetString("email"), sub.GetString("secret"), "unsubscribe")
	if want := "<" + testConfig.URL + "/api/shares.unsubscribe?id=" + sub.Id + "&token=" + token + ">"; msg.Headers["List-Unsubscribe"] != want {
		t.Fatalf("List-Unsubscribe %q, want %q", msg.Headers["List-Unsubscribe"], want)
	}
	if msg.Subject != "“Doc” updated" || !strings.Contains(msg.HTML, "<p>Changed</p>") || !strings.Contains(msg.HTML, teamURL+"/s/abc?ref=subscription-email") {
		t.Fatalf("unexpected email %q %s", msg.Subject, msg.HTML)
	}
	if f.stub.Snippets[0].BaseURL != teamURL+"/s/abc" {
		t.Fatalf("unexpected base URL %q", f.stub.Snippets[0].BaseURL)
	}

	testutil.Set(t, f.app, sub, "unsubscribedAt", types.NowDateTime())
	send(t, f.app, f.m, email, "")
	if len(f.box.all()) != 1 {
		t.Fatal("expected no email after unsubscribing")
	}
}
