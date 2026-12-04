package documents_test

import (
	"net/http"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Ports "should create the personal collection for the personal
// collectionId" from server/routes/api/documents/documents.test.ts.
func TestCreateInPersonalCollection(t *testing.T) {
	f := setup(t)
	f.team.Set("preferences", map[string]any{"personalDocs": true})
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	member := f.as(t, f.member)

	// A create that fails leaves no personal collection behind, as Node
	// creates it in the request's transaction.
	taken := f.doc(t, f.open, f.member, "Taken", nil)
	res := member.Post("/api/documents.create", map[string]any{"id": taken.Id, "collectionId": "personal", "title": "Clash", "publish": true})
	if res.Code == http.StatusOK {
		t.Fatal("created a document with a taken id")
	}
	if n := f.count(t, "collections", dbx.HashExp{"ownerId": f.member.Id}); n != 0 {
		t.Fatalf("%d personal collections after a failed create", n)
	}

	data := member.Post("/api/documents.create", map[string]any{"collectionId": "personal", "title": "First", "publish": true}).Expect(t, http.StatusOK).Data()
	personal, err := f.app.FindFirstRecordByFilter("collections", "teamId = {:team} && ownerId = {:user}", dbx.Params{"team": f.team.Id, "user": f.member.Id})
	if err != nil {
		t.Fatal(err)
	}
	if data["collectionId"] != personal.Id || data["ownerId"] != f.member.Id {
		t.Fatalf("unexpected document %v", data)
	}

	// Created as Collection.findOrCreatePersonal does: private, named
	// Personal, audited, with its owner managing it.
	if personal.GetString("name") != "Personal" || personal.GetString("permission") != "" || personal.GetString("createdById") != f.member.Id || personal.GetString("index") == "" {
		t.Fatalf("unexpected personal collection %v", personal.PublicExport())
	}

	// findOrCreatePersonal gives no sort, so it is the column default.
	var sort map[string]any
	if err := personal.UnmarshalJSONField("sort", &sort); err != nil || sort["field"] != "title" || sort["direction"] != "asc" {
		t.Fatalf("sort = %v (%v), want title asc", sort, err)
	}
	if f.count(t, "events", dbx.HashExp{"name": "collections.create", "outlineCollectionId": personal.Id, "actorId": f.member.Id}) != 1 {
		t.Fatal("expected a collections.create event")
	}
	m, err := f.app.FindFirstRecordByFilter("user_permissions", "outlineCollectionId = {:c} && userId = {:u}", dbx.Params{"c": personal.Id, "u": f.member.Id})
	if err != nil || m.GetString("permission") != "admin" {
		t.Fatalf("expected the owner to manage the collection: %v", err)
	}

	// The second document goes into the same collection.
	data = member.Post("/api/documents.create", map[string]any{"collectionId": "personal", "title": "Second", "publish": true}).Expect(t, http.StatusOK).Data()
	if data["collectionId"] != personal.Id {
		t.Fatalf("second document in %v", data["collectionId"])
	}
	if n := f.count(t, "collections", dbx.HashExp{"ownerId": f.member.Id}); n != 1 {
		t.Fatalf("%d personal collections", n)
	}

	// Someone else's "personal" is their own collection.
	data = f.as(t, f.other).Post("/api/documents.create", map[string]any{"collectionId": "personal", "title": "Other"}).Expect(t, http.StatusOK).Data()
	if data["collectionId"] == personal.Id {
		t.Fatal("created in another user's personal collection")
	}
}

// Ports "should not create the personal collection when turned off".
func TestCreateInPersonalCollectionTurnedOff(t *testing.T) {
	f := setup(t)
	f.team.Set("preferences", map[string]any{"personalDocs": false})
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	f.as(t, f.member).Post("/api/documents.create", map[string]any{"collectionId": "personal", "title": "First", "publish": true}).Expect(t, http.StatusForbidden)
	if n := f.count(t, "collections", dbx.HashExp{"ownerId": f.member.Id}); n != 0 {
		t.Fatalf("%d personal collections", n)
	}

	// Viewers may not create one either (createPersonalCollection).
	f.team.Set("preferences", map[string]any{"personalDocs": true})
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	f.as(t, f.viewer).Post("/api/documents.create", map[string]any{"collectionId": "personal", "title": "First"}).Expect(t, http.StatusForbidden)
	if n := f.count(t, "collections", dbx.HashExp{"ownerId": f.viewer.Id}); n != 0 {
		t.Fatalf("%d personal collections for the viewer", n)
	}
}

// documents.import creates the personal collection in the import's
// transaction, so a failed import leaves none behind.
func TestImportIntoPersonalCollection(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)

	f.stub.ImportError = &content.Error{Status: http.StatusBadRequest, ID: "import_error", Message: "File type text/markdown not supported"}
	member.PostMultipart("/api/documents.import", map[string]string{"collectionId": "personal"}, markdownFile("markdown.md")).Expect(t, http.StatusBadRequest)
	if n := f.count(t, "collections", dbx.HashExp{"ownerId": f.member.Id}); n != 0 {
		t.Fatalf("%d personal collections after a failed import", n)
	}

	f.stub.ImportError = nil
	data := member.PostMultipart("/api/documents.import", map[string]string{"collectionId": "personal", "publish": "true"}, markdownFile("markdown.md")).Expect(t, http.StatusOK).Data()
	personal, err := f.app.FindFirstRecordByFilter("collections", "teamId = {:team} && ownerId = {:user}", dbx.Params{"team": f.team.Id, "user": f.member.Id})
	if err != nil {
		t.Fatal(err)
	}
	if data["collectionId"] != personal.Id || data["publishedAt"] == nil {
		t.Fatalf("unexpected document %v", data)
	}
	if tree := f.tree(t, personal); len(tree) != 1 || tree[0].ID != data["id"] {
		t.Fatalf("unexpected structure %+v", tree)
	}

	// Viewers may not create one, so their import is refused.
	f.as(t, f.viewer).PostMultipart("/api/documents.import", map[string]string{"collectionId": "personal"}, markdownFile("markdown.md")).Expect(t, http.StatusForbidden)
	if n := f.count(t, "collections", dbx.HashExp{"ownerId": f.viewer.Id}); n != 0 {
		t.Fatalf("%d personal collections for the viewer", n)
	}
}

// Ports "should include the owner for the owner and collaborators" of
// describe("personal collection lists") in
// server/routes/api/collections/collections.test.ts.
func TestPersonalDocumentOwner(t *testing.T) {
	f := setup(t)
	f.team.Set("preferences", map[string]any{"personalDocs": true})
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	owner := f.as(t, f.member)
	root := owner.Post("/api/documents.create", map[string]any{"collectionId": "personal", "title": "Root", "publish": true}).Expect(t, http.StatusOK).Data()
	nested := owner.Post("/api/documents.create", map[string]any{"collectionId": "personal", "parentDocumentId": root["id"], "title": "Nested", "publish": true}).Expect(t, http.StatusOK).Data()
	testutil.Save(t, f.app, "user_permissions", map[string]any{
		"documentId": root["id"], "userId": f.other.Id, "permission": "read", "createdById": f.member.Id,
	})

	for key, user := range map[string]*core.Record{"owner": f.member, "collaborator": f.other} {
		data := f.as(t, user).Post("/api/documents.info", map[string]any{"id": nested["id"]}).Expect(t, http.StatusOK).Data()
		if data["ownerId"] != f.member.Id {
			t.Errorf("%s: ownerId %v", key, data["ownerId"])
		}
	}

	public := f.doc(t, f.open, f.member, "Public", nil)
	data := owner.Post("/api/documents.info", map[string]any{"id": public.Id}).Expect(t, http.StatusOK).Data()
	if v, ok := data["ownerId"]; !ok || v != nil {
		t.Errorf("public document ownerId %v (present %v)", v, ok)
	}
}
