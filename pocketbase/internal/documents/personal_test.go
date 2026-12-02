package documents_test

import (
	"net/http"
	"testing"

	"github.com/pocketbase/dbx"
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
	if n, _ := f.app.CountRecords("collections", dbx.HashExp{"ownerId": f.member.Id}); n != 0 {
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
	if n, _ := f.app.CountRecords("collections", dbx.HashExp{"ownerId": f.member.Id}); n != 1 {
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
	if n, _ := f.app.CountRecords("collections", dbx.HashExp{"ownerId": f.member.Id}); n != 0 {
		t.Fatalf("%d personal collections", n)
	}

	// Viewers may not create one either (createPersonalCollection).
	f.team.Set("preferences", map[string]any{"personalDocs": true})
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	f.as(t, f.viewer).Post("/api/documents.create", map[string]any{"collectionId": "personal", "title": "First"}).Expect(t, http.StatusForbidden)
	if n, _ := f.app.CountRecords("collections", dbx.HashExp{"ownerId": f.viewer.Id}); n != 0 {
		t.Fatalf("%d personal collections for the viewer", n)
	}
}
