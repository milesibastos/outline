package realtime

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// Live notifications are presentNotification(undefined, notification) with
// the Notification default scope: the comment, the file operation and the
// published document are embedded, a deleted comment and a draft are not.
func TestNotificationPayloads(t *testing.T) {
	e := newEnv(t, auth.Config{})
	e.listen(e.member)

	doc := e.document(e.open, e.admin, true)
	comment := testutil.Save(t, e.app, "comments", map[string]any{
		"documentId": doc.Id, "createdById": e.admin.Id, "data": `{"type":"doc"}`,
	})
	untitled := testutil.Save(t, e.app, "documents", map[string]any{
		"title": "", "urlId": urls.NewURLID(), "teamId": e.team.Id, "createdById": e.member.Id, "lastModifiedById": e.member.Id,
	})
	op := testutil.Save(t, e.app, "file_operations", map[string]any{
		"type": "export", "state": "complete", "format": "outline-markdown", "teamId": e.team.Id,
		"userId": e.member.Id, "documentId": untitled.Id, "key": "uploads/export.zip", "url": "", "size": 7,
	})
	n := testutil.Save(t, e.app, "notifications", map[string]any{
		"event": "comments.create", "teamId": e.team.Id, "userId": e.member.Id, "actorId": e.admin.Id,
		"documentId": doc.Id, "outlineCollectionId": e.open.Id, "commentId": comment.Id, "fileOperationId": op.Id,
	})

	got := e.perform(events.Event{Name: "notifications.create", ModelID: n.Id, UserID: e.member.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{"member@acme.test": {"notifications.create"}})
	data, _ := got["member@acme.test"][0].Data.(map[string]any)
	c, _ := data["comment"].(map[string]any)
	o, _ := data["fileOperation"].(map[string]any)
	d, _ := data["document"].(map[string]any)
	if c["id"] != comment.Id || o["id"] != op.Id || o["name"] != "Untitled" || d["id"] != doc.Id {
		t.Fatalf("unexpected notification %v", data)
	}

	// A deleted comment and a draft document are left out.
	comment.Set("deletedAt", types.NowDateTime())
	if err := e.app.Save(comment); err != nil {
		t.Fatal(err)
	}
	draft := e.document(e.open, e.admin, false)
	n.Set("documentId", draft.Id)
	if err := e.app.Save(n); err != nil {
		t.Fatal(err)
	}
	got = e.perform(events.Event{Name: "notifications.update", ModelID: n.Id, UserID: e.member.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{"member@acme.test": {"notifications.update"}})
	data, _ = got["member@acme.test"][0].Data.(map[string]any)
	if data["comment"] != nil || data["document"] != nil || data["commentId"] != comment.Id || data["documentId"] != draft.Id {
		t.Fatalf("expected the deleted comment and the draft to be left out, got %v", data)
	}

	// The file operation's own live update names it the same way.
	got = e.perform(events.Event{Name: "fileOperations.update", ModelID: op.Id, ActorID: e.member.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{"member@acme.test": {"fileOperations.update"}})
	if data, _ := got["member@acme.test"][0].Data.(map[string]any); data["name"] != "Untitled" || data["id"] != op.Id {
		t.Fatalf("unexpected file operation %v", data)
	}
}
