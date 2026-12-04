package documents_test

import (
	"net/http"
	"slices"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func (f *fixture) count(t *testing.T, collection string, where dbx.HashExp) int {
	t.Helper()
	n, err := f.app.CountRecords(collection, where)
	if err != nil {
		t.Fatal(err)
	}
	return int(n)
}

func TestUsers(t *testing.T) {
	f := setup(t)
	parent := f.doc(t, f.open, f.admin, "Parent", nil)
	child := f.doc(t, f.open, f.admin, "Child", map[string]any{"parentDocumentId": parent.Id})
	admin := f.as(t, f.admin)

	f.as(t, f.member).Post("/api/documents.add_user", map[string]any{"id": parent.Id, "userId": f.other.Id}).Expect(t, http.StatusForbidden)
	admin.Post("/api/documents.add_user", map[string]any{"id": parent.Id, "userId": f.admin.Id}).Expect(t, http.StatusBadRequest)
	admin.Post("/api/documents.add_user", map[string]any{"id": parent.Id, "userId": f.other.Id, "owner": true, "permission": "read"}).Expect(t, http.StatusBadRequest)

	// A membership reaches the published descendants.
	data := admin.Post("/api/documents.add_user", map[string]any{"id": parent.Id, "userId": f.other.Id, "permission": "read"}).Expect(t, http.StatusOK).Data()
	ms := data["memberships"].([]any)
	if len(ms) != 1 || ms[0].(map[string]any)["permission"] != "read" || len(data["documents"].([]any)) != 0 {
		t.Fatalf("unexpected response %v", data)
	}
	source := ms[0].(map[string]any)["id"].(string)
	if f.find(t, "user_permissions", source).GetString("index") == "" || f.events(t, "documents.add_user", parent.Id) != 1 {
		t.Fatal("expected an index and a documents.add_user event")
	}
	if f.count(t, "user_permissions", dbx.HashExp{"documentId": child.Id, "sourceId": source, "permission": "read"}) != 1 {
		t.Fatal("expected the child to inherit the membership")
	}

	// A new permission reaches the copies, and owners get manage.
	admin.Post("/api/documents.add_user", map[string]any{"id": parent.Id, "userId": f.other.Id, "permission": "read_write"}).Expect(t, http.StatusOK)
	if f.count(t, "user_permissions", dbx.HashExp{"documentId": child.Id, "sourceId": source, "permission": "read_write"}) != 1 {
		t.Fatal("expected the copy to follow the permission")
	}
	// Owner changes are saved silently, with a documents.update event.
	const updatedAt = "2020-01-01 00:00:00.000Z"
	if _, err := f.app.DB().Update("documents", dbx.Params{"updatedAt": updatedAt}, dbx.HashExp{"id": parent.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	updates := f.events(t, "documents.update", parent.Id)
	data = admin.Post("/api/documents.add_user", map[string]any{"id": parent.Id, "userId": f.other.Id, "owner": true}).Expect(t, http.StatusOK).Data()
	if len(data["documents"].([]any)) != 1 || !slices.Equal(f.find(t, "documents", parent.Id).GetStringSlice("ownerIds"), []string{f.other.Id}) {
		t.Fatalf("expected an owner, got %v", data)
	}
	if f.find(t, "user_permissions", source).GetString("permission") != "admin" || f.events(t, "documents.add_owner", parent.Id) != 1 {
		t.Fatal("expected the owner to manage the document")
	}
	if got := f.find(t, "documents", parent.Id).GetString("updatedAt"); got != updatedAt || f.events(t, "documents.update", parent.Id) != updates+1 {
		t.Fatalf("expected a silent save with an event, got updatedAt %s", got)
	}

	// Other access removes the ownership.
	admin.Post("/api/documents.add_user", map[string]any{"id": parent.Id, "userId": f.other.Id, "permission": "read"}).Expect(t, http.StatusOK)
	if len(f.find(t, "documents", parent.Id).GetStringSlice("ownerIds")) != 0 {
		t.Fatal("expected the ownership removed")
	}
	if got := f.find(t, "documents", parent.Id).GetString("updatedAt"); got != updatedAt || f.events(t, "documents.remove_owner", parent.Id) != 1 {
		t.Fatalf("expected a silent save with a remove_owner event, got updatedAt %s", got)
	}

	// Inherited access is removed with its source.
	admin.Post("/api/documents.remove_user", map[string]any{"id": child.Id, "userId": f.other.Id}).Expect(t, http.StatusBadRequest)
	admin.Post("/api/documents.remove_user", map[string]any{"id": parent.Id, "userId": f.other.Id}).Expect(t, http.StatusOK)
	if f.count(t, "user_permissions", dbx.HashExp{"userId": f.other.Id}) != 0 || f.events(t, "documents.remove_user", parent.Id) != 1 {
		t.Fatal("expected the memberships removed with an event")
	}
	if n := len(f.stub.Disconnected); n == 0 || !slices.Equal(f.stub.Disconnected[n-1].UserIDs, []string{f.other.Id}) {
		t.Fatalf("expected the user disconnected, got %v", f.stub.Disconnected)
	}
	admin.Post("/api/documents.remove_user", map[string]any{"id": parent.Id, "userId": f.other.Id}).Expect(t, http.StatusNotFound)
}

func TestGroups(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.admin, "Doc", nil)
	group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Team", "teamId": f.team.Id, "createdById": f.admin.Id})
	testutil.Save(t, f.app, "group_users", map[string]any{"groupId": group.Id, "userId": f.other.Id, "createdById": f.admin.Id})
	admin := f.as(t, f.admin)

	f.as(t, f.member).Post("/api/documents.add_group", map[string]any{"id": d.Id, "groupId": group.Id}).Expect(t, http.StatusForbidden)
	data := admin.Post("/api/documents.add_group", map[string]any{"id": d.Id, "groupId": group.Id}).Expect(t, http.StatusOK).Data()
	if m := data["groupMemberships"].([]any)[0].(map[string]any); m["permission"] != "read_write" || f.events(t, "documents.add_group", d.Id) != 1 {
		t.Fatalf("unexpected group membership %v", m)
	}
	admin.Post("/api/documents.remove_group", map[string]any{"id": d.Id, "groupId": group.Id}).Expect(t, http.StatusOK)
	if f.count(t, "group_permissions", dbx.HashExp{"documentId": d.Id}) != 0 || f.events(t, "documents.remove_group", d.Id) != 1 {
		t.Fatal("expected the group membership removed with an event")
	}
	if n := len(f.stub.Disconnected); n == 0 || !slices.Equal(f.stub.Disconnected[n-1].UserIDs, []string{f.other.Id}) {
		t.Fatalf("expected the group's members disconnected, got %v", f.stub.Disconnected)
	}
}
