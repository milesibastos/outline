package mail_test

import (
	"testing"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Ports server/models/Notification.test.ts (Notification.emailReferences).
func TestNotificationEmailReferences(t *testing.T) {
	app := testutil.App(t)
	m := mail.New(mail.Config{URL: "https://app.outline.dev"}, nil)
	team := testutil.Team(t, app, "Acme")
	user := testutil.User(t, app, team, "user@acme.test", "member")
	doc := testutil.Document(t, app, nil, user, "Doc", nil)
	notifications, err := app.FindCollectionByNameOrId("notifications")
	if err != nil {
		t.Fatal(err)
	}
	references := func(t *testing.T, fields map[string]any) string {
		t.Helper()
		n := core.NewRecord(notifications)
		n.Load(fields)
		refs, err := m.References(app, n)
		if err != nil {
			t.Fatal(err)
		}
		return refs
	}
	expect := func(t *testing.T, got, name string) {
		t.Helper()
		if want := "<" + name + "@outline.dev>"; got != want {
			t.Fatalf("references %q, want %q", got, want)
		}
	}
	comment := func(t *testing.T, parent string) *core.Record {
		return testutil.Save(t, app, "comments", map[string]any{
			"documentId": doc.Id, "createdById": user.Id, "parentCommentId": parent, "data": map[string]any{"type": "doc"},
		})
	}

	t.Run("should return no reference for an unsupported notification", func(t *testing.T) {
		if refs := references(t, map[string]any{"event": mail.EventAddUserToDocument, "documentId": doc.Id}); refs != "" {
			t.Fatalf("unexpected references %q", refs)
		}
	})
	t.Run("should return document update reference", func(t *testing.T) {
		t.Run("document published", func(t *testing.T) {
			expect(t, references(t, map[string]any{"event": mail.EventPublishDocument, "documentId": doc.Id}), doc.Id+"-updates")
		})
		t.Run("document updated", func(t *testing.T) {
			expect(t, references(t, map[string]any{"event": mail.EventUpdateDocument, "documentId": doc.Id}), doc.Id+"-updates")
		})
	})
	t.Run("should return mention reference", func(t *testing.T) {
		t.Run("mentioned in document", func(t *testing.T) {
			expect(t, references(t, map[string]any{"event": mail.EventMentionedInDocument, "documentId": doc.Id}), doc.Id+"-mentions")
		})
		t.Run("mentioned in comment", func(t *testing.T) {
			expect(t, references(t, map[string]any{"event": mail.EventMentionedInComment, "documentId": doc.Id}), doc.Id+"-mentions")
		})
		t.Run("group mentioned in document", func(t *testing.T) {
			expect(t, references(t, map[string]any{"event": mail.EventGroupMentionedInDocument, "documentId": doc.Id}), doc.Id+"-group-mentions")
		})
		t.Run("group mentioned in comment", func(t *testing.T) {
			expect(t, references(t, map[string]any{"event": mail.EventGroupMentionedInComment, "documentId": doc.Id}), doc.Id+"-group-mentions")
		})
	})
	t.Run("should return comment reference", func(t *testing.T) {
		parent := comment(t, "")
		t.Run("first comment in a thread", func(t *testing.T) {
			expect(t, references(t, map[string]any{"event": mail.EventCreateComment, "commentId": parent.Id}), parent.Id+"-comments")
		})
		t.Run("child comments in a thread", func(t *testing.T) {
			child := comment(t, parent.Id)
			expect(t, references(t, map[string]any{"event": mail.EventCreateComment, "commentId": child.Id}), parent.Id+"-comments")
		})
	})
}
