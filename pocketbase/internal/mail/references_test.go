package mail_test

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Ports server/models/Notification.test.ts (Notification.emailReferences).
func TestNotificationEmailReferences(t *testing.T) {
	app := testutil.App(t)
	m := mail.New(testConfig, nil)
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

	// The groups and their cases are Node's: group mentions are among the
	// mention cases.
	for _, group := range []struct {
		title string
		cases []struct{ title, event, suffix string }
	}{
		{"should return document update reference", []struct{ title, event, suffix string }{
			{"document published", mail.EventPublishDocument, "-updates"},
			{"document updated", mail.EventUpdateDocument, "-updates"},
		}},
		{"should return mention reference", []struct{ title, event, suffix string }{
			{"mentioned in document", mail.EventMentionedInDocument, "-mentions"},
			{"mentioned in comment", mail.EventMentionedInComment, "-mentions"},
			{"group mentioned in document", mail.EventGroupMentionedInDocument, "-group-mentions"},
			{"group mentioned in comment", mail.EventGroupMentionedInComment, "-group-mentions"},
		}},
	} {
		t.Run(group.title, func(t *testing.T) {
			for _, c := range group.cases {
				t.Run(c.title, func(t *testing.T) {
					expect(t, references(t, map[string]any{"event": c.event, "documentId": doc.Id}), doc.Id+c.suffix)
				})
			}
		})
	}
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
