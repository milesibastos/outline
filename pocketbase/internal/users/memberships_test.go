package users_test

import (
	"fmt"
	"net/http"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// userMemberships.test.ts

var urlIDs = 0

// shared sets up a private collection of owner and a member to share with.
func (f *fixture) shared(t *testing.T) (owner, member, coll *core.Record) {
	t.Helper()
	owner = f.user(t, "admin", nil)
	member = f.user(t, "member", nil)
	data := f.as(t, owner).Post("/api/collections.create", map[string]any{"name": "Private"}).Expect(t, http.StatusOK).Data()
	coll, err := f.app.FindRecordById("collections", data["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	return owner, member, coll
}

func (f *fixture) doc(t *testing.T, c, user, parent *core.Record) *core.Record {
	t.Helper()
	urlIDs++
	data := map[string]any{
		"title": "Doc", "urlId": fmt.Sprintf("usr%07d", urlIDs), "teamId": f.team.Id,
		"createdById": user.Id, "lastModifiedById": user.Id, "publishedAt": types.NowDateTime(),
		"content": content.EmptyDoc, "outlineCollectionId": c.Id,
	}
	if parent != nil {
		data["parentDocumentId"] = parent.Id
	}
	return testutil.Save(t, f.app, "documents", data)
}

func (f *fixture) share(t *testing.T, owner, doc, member *core.Record) map[string]any {
	t.Helper()
	data := f.as(t, owner).Post("/api/documents.add_user", map[string]any{"id": doc.Id, "userId": member.Id}).Expect(t, http.StatusOK).Data()
	return data["memberships"].([]any)[0].(map[string]any)
}

func listedDocuments(t *testing.T, res testutil.Response) (memberships, documents []any) {
	t.Helper()
	data := res.Expect(t, http.StatusOK).Data()
	return data["memberships"].([]any), data["documents"].([]any)
}

func TestMembershipsList(t *testing.T) {
	f := setup(t)
	owner, member, coll := f.shared(t)
	doc := f.doc(t, coll, owner, nil)
	f.share(t, owner, doc, member)

	res := f.as(t, member).Post("/api/userMemberships.list", nil)
	ms, docs := listedDocuments(t, res)
	if len(ms) != 1 || len(docs) != 1 {
		t.Fatalf("expected one shared document, got %v", res.Data())
	}
	m := ms[0].(map[string]any)
	if docs[0].(map[string]any)["id"] != doc.Id || m["documentId"] != doc.Id || m["userId"] != member.Id || m["index"] == nil {
		t.Fatalf("unexpected membership %v", m)
	}
	policies := res.JSON["policies"].([]any)
	if len(policies) != 2 || policies[1].(map[string]any)["abilities"].(map[string]any)["update"] != true {
		t.Fatalf("expected document and membership policies, got %v", policies)
	}
}

func TestMembershipsListSkipsDeletedAndArchived(t *testing.T) {
	f := setup(t)
	owner, member, coll := f.shared(t)
	docs := []*core.Record{f.doc(t, coll, owner, nil), f.doc(t, coll, owner, nil), f.doc(t, coll, owner, nil)}
	for _, d := range docs {
		f.share(t, owner, d, member)
	}
	f.as(t, owner).Post("/api/documents.delete", map[string]any{"id": docs[0].Id}).Expect(t, http.StatusOK)
	f.as(t, owner).Post("/api/documents.archive", map[string]any{"id": docs[1].Id}).Expect(t, http.StatusOK)

	ms, listed := listedDocuments(t, f.as(t, member).Post("/api/userMemberships.list", nil))
	if len(ms) != 1 || ms[0].(map[string]any)["documentId"] != docs[2].Id || len(listed) != 1 || listed[0].(map[string]any)["id"] != docs[2].Id {
		t.Fatalf("expected only the active document, got %v %v", ms, listed)
	}
}

func TestMembershipsListNesting(t *testing.T) {
	f := setup(t)
	owner, member, coll := f.shared(t)
	parent := f.doc(t, coll, owner, nil)
	child := f.doc(t, coll, owner, parent)
	grandchild := f.doc(t, coll, owner, child)

	// A document shared on its own while its parent is not is a root.
	f.share(t, owner, child, member)
	ms, _ := listedDocuments(t, f.as(t, member).Post("/api/userMemberships.list", nil))
	if len(ms) != 1 || ms[0].(map[string]any)["documentId"] != child.Id {
		t.Fatalf("expected the child as a root, got %v", ms)
	}

	// Documents that inherit from a shared ancestor are nested under it.
	f.share(t, owner, grandchild, member)
	f.share(t, owner, parent, member)
	ms, _ = listedDocuments(t, f.as(t, member).Post("/api/userMemberships.list", nil))
	if len(ms) != 1 || ms[0].(map[string]any)["documentId"] != parent.Id {
		t.Fatalf("expected only the parent, got %v", ms)
	}
}

func TestMembershipsUpdate(t *testing.T) {
	f := setup(t)
	owner, member, coll := f.shared(t)
	doc := f.doc(t, coll, owner, nil)
	m := f.share(t, owner, doc, member)

	data := f.as(t, member).Post("/api/userMemberships.update", map[string]any{"id": m["id"], "index": "V"}).Expect(t, http.StatusOK).Data()
	if data["documentId"] != doc.Id || data["userId"] != member.Id || data["index"] != "V" || f.events(t, "userMemberships.update", m["id"].(string)) != 1 {
		t.Fatalf("expected the index updated with an event, got %v", data)
	}
	f.as(t, member).Post("/api/userMemberships.update", map[string]any{"id": m["id"], "index": "\x01"}).Expect(t, http.StatusBadRequest)
	f.as(t, f.user(t, "member", nil)).Post("/api/userMemberships.update", map[string]any{"id": m["id"], "index": "W"}).Expect(t, http.StatusForbidden)
}
