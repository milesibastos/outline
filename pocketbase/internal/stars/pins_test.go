package stars_test

// Mirrors server/routes/api/pins/pins.test.ts, plus the pin limit.

import (
	"net/http"
	"slices"
	"testing"

	"github.com/pocketbase/dbx"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func TestPinsCreate(t *testing.T) {
	f := setup(t)
	admin, member, stranger := f.as(t, f.admin), f.as(t, f.member), f.as(t, f.stranger)
	d := f.doc(t, f.open, f.admin, nil)

	// should not pin to a personal collection
	personal := testutil.Save(t, f.app, "collections", map[string]any{
		"name": "Personal", "teamId": f.team.Id, "createdById": f.admin.Id, "ownerId": f.admin.Id,
	})
	admin.Post("/api/pins.create", map[string]any{"documentId": d.Id, "collectionId": personal.Id}).Expect(t, http.StatusForbidden)

	// should fail with status 400 when the document is not in the collection
	admin.Post("/api/pins.create", map[string]any{"documentId": d.Id, "collectionId": f.closed.Id}).Expect(t, http.StatusBadRequest)

	// should fail with status 401 unauthorized when user token is missing
	expectMessage(t, f.anonymous(t, "/api/pins.create"), "Authentication required")

	// should fail with status 400 bad request when documentId is not
	// supplied, invalid, or the index is invalid
	expectMessage(t, member.Post("/api/pins.create", nil).Expect(t, http.StatusBadRequest), "documentId: required")
	expectMessage(t, member.Post("/api/pins.create", map[string]any{"documentId": "foo"}).Expect(t, http.StatusBadRequest),
		"documentId: must be uuid or url slug")
	expectMessage(t, member.Post("/api/pins.create", map[string]any{"documentId": "foo1234567", "index": "😀"}).Expect(t, http.StatusBadRequest),
		"index: must be between x20 to x7E ASCII")

	// should fail with status 403 forbidden when user is disallowed to read
	// the document, to update the collection, to pin the document (a draft)
	// or to pin it to the home page
	expectMessage(t, stranger.Post("/api/pins.create", map[string]any{"documentId": d.Id}).Expect(t, http.StatusForbidden), "Authorization error")
	member.Post("/api/pins.create", map[string]any{"documentId": d.Id, "collectionId": f.open.Id}).Expect(t, http.StatusForbidden)
	draft := f.draft(t, f.open, f.admin)
	admin.Post("/api/pins.create", map[string]any{"documentId": draft.Id, "collectionId": f.open.Id}).Expect(t, http.StatusForbidden)
	member.Post("/api/pins.create", map[string]any{"documentId": d.Id}).Expect(t, http.StatusForbidden)

	// should succeed with status 200 ok when user is allowed to pin
	res := admin.Post("/api/pins.create", map[string]any{"documentId": d.Id}).Expect(t, http.StatusOK)
	home := res.Data()
	if home["documentId"] != d.Id || home["collectionId"] != nil || home["index"] == nil {
		t.Fatalf("unexpected pin %v", home)
	}
	if p := res.JSON["policies"].([]any)[0].(map[string]any)["abilities"].(map[string]any); p["update"] != true || p["delete"] != true {
		t.Fatalf("unexpected policy %v", p)
	}
	if f.count(t, "events", dbx.HashExp{"name": "pins.create", "modelId": home["id"].(string)}) != 1 {
		t.Fatal("expected one pins.create event")
	}

	// should succeed with status 200 ok when valid collectionId is supplied
	inCollection := admin.Post("/api/pins.create", map[string]any{"documentId": d.Id, "collectionId": f.open.Id}).Expect(t, http.StatusOK).Data()
	if inCollection["collectionId"] != f.open.Id || inCollection["id"] == home["id"] {
		t.Fatalf("unexpected collection pin %v", inCollection)
	}

	// should succeed with status 200 ok when documentId is a url slug, and
	// return the existing pin
	again := admin.Post("/api/pins.create", map[string]any{"documentId": "my-doc-" + d.GetString("urlId")}).Expect(t, http.StatusOK).Data()
	if again["id"] != home["id"] {
		t.Fatalf("expected the existing pin, got %v", again)
	}

	// New pins go last.
	second := admin.Post("/api/pins.create", map[string]any{"documentId": f.doc(t, f.open, f.admin, nil).Id}).Expect(t, http.StatusOK).Data()
	if second["index"].(string) <= home["index"].(string) {
		t.Fatalf("expected %v after %v", second, home)
	}
}

func TestPinsCreateLimit(t *testing.T) {
	f := setup(t)
	admin := f.as(t, f.admin)

	// should remove pins when a document is deleted
	trashed := f.doc(t, f.open, f.admin, nil)
	for i := range 8 {
		d := trashed
		if i > 0 {
			d = f.doc(t, f.open, f.admin, nil)
		}
		f.pin(t, d, "", "")
	}
	res := admin.Post("/api/pins.create", map[string]any{"documentId": f.doc(t, f.open, f.admin, nil).Id}).Expect(t, http.StatusBadRequest)
	expectMessage(t, res, "You cannot pin more than 8 documents")

	admin.Post("/api/documents.delete", map[string]any{"id": trashed.Id}).Expect(t, http.StatusOK)
	if f.count(t, "pins", dbx.HashExp{"documentId": trashed.Id}) != 0 {
		t.Fatal("expected the deleted document's pins removed")
	}
	admin.Post("/api/pins.create", map[string]any{"documentId": f.doc(t, f.open, f.admin, nil).Id}).Expect(t, http.StatusOK)
}

// should remove pins when a collection is deleted
func TestPinsRemovedWithCollection(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.admin, nil)
	f.pin(t, d, "", "a")
	f.as(t, f.admin).Post("/api/collections.delete", map[string]any{"id": f.open.Id}).Expect(t, http.StatusOK)
	if f.count(t, "pins", dbx.HashExp{"documentId": d.Id}) != 0 {
		t.Fatal("expected the collection's pins removed")
	}
}

func TestPinsInfo(t *testing.T) {
	f := setup(t)
	admin, member := f.as(t, f.admin), f.as(t, f.member)

	// should provide info about a home pin
	d := f.doc(t, f.open, f.admin, nil)
	created := admin.Post("/api/pins.create", map[string]any{"documentId": d.Id}).Expect(t, http.StatusOK).Data()
	pin := admin.Post("/api/pins.info", map[string]any{"documentId": d.Id}).Expect(t, http.StatusOK).Data()
	if pin["id"] != created["id"] || pin["documentId"] != d.Id || pin["collectionId"] != nil {
		t.Fatalf("unexpected home pin %v", pin)
	}

	// should provide info about a pin created by another user
	if got := member.Post("/api/pins.info", map[string]any{"documentId": d.Id}).Expect(t, http.StatusOK).Data(); got["id"] != created["id"] {
		t.Fatalf("unexpected pin %v", got)
	}

	// should provide info about a collection pin
	own := f.collection(t, f.member, "Mine", "read_write")
	md := f.doc(t, own, f.member, nil)
	member.Post("/api/pins.create", map[string]any{"documentId": md.Id, "collectionId": own.Id}).Expect(t, http.StatusOK)
	pin = member.Post("/api/pins.info", map[string]any{"documentId": md.Id, "collectionId": own.Id}).Expect(t, http.StatusOK).Data()
	if pin["documentId"] != md.Id || pin["collectionId"] != own.Id {
		t.Fatalf("unexpected collection pin %v", pin)
	}

	// should return 204 if no pin for input
	res := member.Post("/api/pins.info", map[string]any{"documentId": md.Id, "collectionId": nil})
	res.Expect(t, http.StatusNoContent)
	if res.Body.Len() != 0 {
		t.Fatalf("expected no body, got %s", res.Body)
	}

	// The document must be readable.
	member.Post("/api/pins.info", map[string]any{"documentId": f.doc(t, f.closed, f.admin, nil).Id}).Expect(t, http.StatusForbidden)
}

func TestPinsList(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	docs := []string{f.doc(t, f.open, f.admin, nil).Id, f.doc(t, f.open, f.admin, nil).Id}
	pins := []string{
		f.pin(t, f.find(t, "documents", docs[0]), "", "a").Id,
		f.pin(t, f.find(t, "documents", docs[1]), "", "b").Id,
	}

	// should fail with status 401 unauthorized when user token is missing
	expectMessage(t, f.anonymous(t, "/api/pins.list"), "Authentication required")

	// should succeed with status 200 ok returning pinned documents
	res := member.Post("/api/pins.list", nil).Expect(t, http.StatusOK)
	data := res.JSON["data"].(map[string]any)
	if !slices.Equal(ids(data["pins"], "id"), pins) || !slices.Equal(ids(data["documents"], "id"), docs) {
		t.Fatalf("unexpected home pins %v", data)
	}
	if got := ids(res.JSON["policies"], "id"); !slices.Equal(got, append(slices.Clone(docs), pins...)) {
		t.Fatalf("unexpected policies %v", got)
	}

	// should succeed with status 200 ok returning pinned documents filtered
	// by collectionId supplied
	data = member.Post("/api/pins.list", map[string]any{"collectionId": f.open.Id}).Expect(t, http.StatusOK).JSON["data"].(map[string]any)
	if len(ids(data["pins"], "id")) != 0 || len(ids(data["documents"], "id")) != 0 {
		t.Fatalf("expected no collection pins, got %v", data)
	}

	// should succeed with status 200 ok when user can access the collection
	collectionPin := f.pin(t, f.find(t, "documents", docs[0]), f.open.Id, "a")
	data = member.Post("/api/pins.list", map[string]any{"collectionId": f.open.Id}).Expect(t, http.StatusOK).JSON["data"].(map[string]any)
	if !slices.Equal(ids(data["pins"], "id"), []string{collectionPin.Id}) || !slices.Equal(ids(data["documents"], "id"), docs[:1]) {
		t.Fatalf("unexpected collection pins %v", data)
	}

	// should fail with status 403 forbidden when user cannot access the
	// collection, or when it does not exist
	secret := f.doc(t, f.closed, f.admin, nil)
	f.pin(t, secret, f.closed.Id, "a")
	expectMessage(t, member.Post("/api/pins.list", map[string]any{"collectionId": f.closed.Id}).Expect(t, http.StatusForbidden), "Authorization error")
	member.Post("/api/pins.list", map[string]any{"collectionId": "00000000-0000-0000-0000-000000000000"}).Expect(t, http.StatusForbidden)

	// should not return home pins for documents in a collection the user
	// cannot read
	hidden := f.pin(t, secret, "", "c")
	data = member.Post("/api/pins.list", nil).Expect(t, http.StatusOK).JSON["data"].(map[string]any)
	if got := ids(data["pins"], "id"); !slices.Equal(got, pins) {
		t.Fatalf("expected %s hidden, got %v", hidden.Id, got)
	}
	if got := ids(f.as(t, f.admin).Post("/api/pins.list", nil).Expect(t, http.StatusOK).JSON["data"].(map[string]any)["pins"], "id"); len(got) != 3 {
		t.Fatalf("expected admin to see every home pin, got %v", got)
	}
}

func TestPinsUpdate(t *testing.T) {
	f := setup(t)
	admin, member := f.as(t, f.admin), f.as(t, f.member)
	pin := f.pin(t, f.doc(t, f.open, f.admin, nil), "", "a")

	// should fail with status 401 unauthorized when user token is missing
	expectMessage(t, f.anonymous(t, "/api/pins.update"), "Authentication required")

	// should fail with status 400 bad request when id or index is missing,
	// or the index is invalid
	admin.Post("/api/pins.update", nil).Expect(t, http.StatusBadRequest)
	admin.Post("/api/pins.update", map[string]any{"id": pin.Id}).Expect(t, http.StatusBadRequest)
	expectMessage(t, admin.Post("/api/pins.update", map[string]any{"id": pin.Id, "index": "😀"}).Expect(t, http.StatusBadRequest),
		"index: must be between x20 to x7E ASCII")

	// should fail with status 403 forbidden when user is disallowed to
	// update the pin
	expectMessage(t, member.Post("/api/pins.update", map[string]any{"id": pin.Id, "index": "b"}).Expect(t, http.StatusForbidden), "Authorization error")
	f.as(t, f.stranger).Post("/api/pins.update", map[string]any{"id": pin.Id, "index": "b"}).Expect(t, http.StatusForbidden)

	// should succeed with status 200 ok and when user is allowed to update
	// the pin
	data := admin.Post("/api/pins.update", map[string]any{"id": pin.Id, "index": "b"}).Expect(t, http.StatusOK).Data()
	if data["id"] != pin.Id || data["index"] != "b" {
		t.Fatalf("unexpected pin %v", data)
	}
	if f.count(t, "events", dbx.HashExp{"name": "pins.update", "modelId": pin.Id}) != 1 {
		t.Fatal("expected a pins.update event")
	}

	// A collection pin follows the document's pin policy, and a missing
	// pin is not found (rejectOnEmpty).
	own := f.collection(t, f.member, "Mine", "read_write")
	collectionPin := f.pin(t, f.doc(t, own, f.member, nil), own.Id, "a")
	member.Post("/api/pins.update", map[string]any{"id": collectionPin.Id, "index": "c"}).Expect(t, http.StatusOK)
	member.Post("/api/pins.update", map[string]any{"id": "0b4f1c1e-0000-4000-8000-000000000001", "index": "c"}).Expect(t, http.StatusNotFound)
}

func TestPinsDelete(t *testing.T) {
	f := setup(t)
	admin := f.as(t, f.admin)
	pin := f.pin(t, f.doc(t, f.open, f.admin, nil), "", "a")

	// should fail with status 401 unauthorized when user token is missing
	expectMessage(t, f.anonymous(t, "/api/pins.delete"), "Authentication required")

	// should fail with status 400 bad request when id is missing
	admin.Post("/api/pins.delete", nil).Expect(t, http.StatusBadRequest)

	// should fail with status 403 forbidden when user is disallowed to
	// delete the pin
	expectMessage(t, f.as(t, f.member).Post("/api/pins.delete", map[string]any{"id": pin.Id}).Expect(t, http.StatusForbidden), "Authorization error")

	// should succeed with status 200 ok when user is allowed to delete the
	// pin
	if res := admin.Post("/api/pins.delete", map[string]any{"id": pin.Id}).Expect(t, http.StatusOK); res.JSON["success"] != true {
		t.Fatalf("unexpected response %v", res.JSON)
	}
	if f.count(t, "pins", dbx.HashExp{"id": pin.Id}) != 0 || f.count(t, "events", dbx.HashExp{"name": "pins.delete", "modelId": pin.Id}) != 1 {
		t.Fatal("expected the pin deleted and audited")
	}
}
