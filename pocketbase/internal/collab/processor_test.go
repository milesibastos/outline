package collab_test

import (
	"slices"
	"testing"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/collab"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// The cases mirror CollaborationAuthorizationProcessor.test.ts.

func target(t *testing.T, app core.App, ev events.Event) (content.DisconnectTarget, bool) {
	t.Helper()
	got, ok, err := collab.DisconnectTargetFor(app, ev)
	if err != nil {
		t.Fatal(err)
	}
	return got, ok
}

func addUser(data map[string]any, changes *events.Changes) events.Event {
	return events.Event{
		Name: "collections.add_user", TeamID: "team-id", ActorID: "actor-id", UserID: "user-id",
		ModelID: "membership-id", CollectionID: "collection-id", Data: data, Changes: changes,
	}
}

func TestDisconnectWhenAMembershipIsCreated(t *testing.T) {
	app := testutil.App(t)
	got, ok := target(t, app, addUser(map[string]any{"isNew": true}, nil))
	if !ok || !slices.Equal(got.UserIDs, []string{"user-id"}) || got.CollectionID != "collection-id" {
		t.Fatalf("target %+v %v", got, ok)
	}
}

func TestDisconnectWhenAMembershipPermissionChanged(t *testing.T) {
	app := testutil.App(t)
	_, ok := target(t, app, addUser(map[string]any{"isNew": false}, &events.Changes{
		Attributes: map[string]any{"permission": "read"}, Previous: map[string]any{"permission": "read_write"},
	}))
	if !ok {
		t.Fatal("expected a disconnect")
	}
}

func TestNoDisconnectWhenAMembershipIndexChanged(t *testing.T) {
	app := testutil.App(t)
	_, ok := target(t, app, addUser(map[string]any{"isNew": false}, &events.Changes{
		Attributes: map[string]any{"index": "P"}, Previous: map[string]any{"index": "O"},
	}))
	if ok {
		t.Fatal("expected no disconnect")
	}
}

func TestDisconnectWhenAMembershipIsRemoved(t *testing.T) {
	app := testutil.App(t)
	ev := addUser(nil, nil)
	ev.Name = "collections.remove_user"
	got, ok := target(t, app, ev)
	if !ok || !slices.Equal(got.UserIDs, []string{"user-id"}) || got.CollectionID != "collection-id" {
		t.Fatalf("target %+v %v", got, ok)
	}
}

// A document membership is inherited, so the document is not the scope.
func TestDocumentMembershipIsNotScopedToTheDocument(t *testing.T) {
	app := testutil.App(t)
	got, ok := target(t, app, events.Event{Name: "documents.remove_user", UserID: "user-id", ModelID: "membership-id", DocumentID: "document-id"})
	if !ok || !slices.Equal(got.UserIDs, []string{"user-id"}) || got.CollectionID != "" || got.DocumentIDs != nil {
		t.Fatalf("target %+v %v", got, ok)
	}
}

// The sidecar knows no groups: a group's members are the target, and an
// empty group closes nothing.
func TestDocumentGroupMembershipTargetsItsMembers(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	user := testutil.User(t, app, team, "a@acme.test", "member")
	group := testutil.Save(t, app, "groups", map[string]any{"name": "G", "teamId": team.Id, "createdById": user.Id})
	ev := events.Event{Name: "documents.remove_group", ModelID: group.Id, DocumentID: "document-id", Data: map[string]any{"membershipId": "m"}}

	if _, ok := target(t, app, ev); ok {
		t.Fatal("an empty group closed connections")
	}
	testutil.Save(t, app, "group_users", map[string]any{"groupId": group.Id, "userId": user.Id, "createdById": user.Id})
	got, ok := target(t, app, ev)
	if !ok || !slices.Equal(got.UserIDs, []string{user.Id}) || got.DocumentIDs != nil {
		t.Fatalf("target %+v %v", got, ok)
	}
}

func TestDisconnectTheDocumentTree(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	user := testutil.User(t, app, team, "a@acme.test", "member")
	doc := func(parent string, deleted bool) *core.Record {
		data := map[string]any{"title": "Doc", "urlId": urls.NewURLID(), "teamId": team.Id, "createdById": user.Id, "lastModifiedById": user.Id, "parentDocumentId": parent}
		if deleted {
			data["deletedAt"] = "2026-12-01 10:00:00.000Z"
		}
		return testutil.Save(t, app, "documents", data)
	}
	root := doc("", false)
	child := doc(root.Id, false)
	// Descendants are already in their new state when the event is processed.
	grandchild := doc(child.Id, true)

	for _, name := range []string{"documents.archive", "documents.unarchive", "documents.delete"} {
		got, ok := target(t, app, events.Event{Name: name, DocumentID: root.Id})
		want := []string{root.Id, child.Id, grandchild.Id}
		slices.Sort(want)
		have := slices.Clone(got.DocumentIDs)
		slices.Sort(have)
		if !ok || !slices.Equal(have, want) || got.DocumentIDs[0] != root.Id {
			t.Fatalf("%s: target %+v %v", name, got, ok)
		}
	}
}

func TestDisconnectThePermanentlyDeletedDocument(t *testing.T) {
	app := testutil.App(t)
	got, ok := target(t, app, events.Event{Name: "documents.permanent_delete", DocumentID: "document-id", CollectionID: "collection-id"})
	if !ok || !slices.Equal(got.DocumentIDs, []string{"document-id"}) || got.CollectionID != "" {
		t.Fatalf("target %+v %v", got, ok)
	}
}

func TestDisconnectAllOfTheUsersConnections(t *testing.T) {
	app := testutil.App(t)
	for _, name := range []string{"users.demote", "users.suspend", "users.delete", "users.signout"} {
		got, ok := target(t, app, events.Event{Name: name, UserID: "user-id", Data: map[string]any{"name": "User"}})
		if !ok || !slices.Equal(got.UserIDs, []string{"user-id"}) {
			t.Fatalf("%s: target %+v %v", name, got, ok)
		}
	}
}

func TestDisconnectTheMovedDocuments(t *testing.T) {
	app := testutil.App(t)
	got, ok := target(t, app, events.Event{Name: "documents.move", Data: map[string]any{"documentIds": []any{"a", "b"}, "collectionIds": []any{"c"}}})
	if !ok || !slices.Equal(got.DocumentIDs, []string{"a", "b"}) {
		t.Fatalf("target %+v %v", got, ok)
	}
}
