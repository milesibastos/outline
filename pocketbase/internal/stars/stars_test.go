package stars_test

// Mirrors server/routes/api/stars/stars.test.ts, plus starIndexing and the
// star policy.

import (
	"net/http"
	"slices"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
)

func TestStarsCreate(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)

	// should fail with status 400 bad request when both documentId and
	// collectionId are missing
	res := member.Post("/api/stars.create", nil).Expect(t, http.StatusBadRequest)
	expectMessage(t, res, "body: One of documentId or collectionId is required")
	res = member.Post("/api/stars.create", map[string]any{"documentId": "foo"}).Expect(t, http.StatusBadRequest)
	expectMessage(t, res, "documentId: Must be uuid or url slug")
	res = member.Post("/api/stars.create", map[string]any{"collectionId": f.open.Id, "index": "😀"}).Expect(t, http.StatusBadRequest)
	expectMessage(t, res, "index: Must be between x20 to x7E ASCII")

	// optional() refuses null.
	member.Post("/api/stars.create", map[string]any{"documentId": nil, "collectionId": f.open.Id}).Expect(t, http.StatusBadRequest)
	member.Post("/api/stars.create", map[string]any{"collectionId": nil}).Expect(t, http.StatusBadRequest)

	// should create a star
	d := f.doc(t, f.open, f.member, nil)
	res = member.Post("/api/stars.create", map[string]any{"documentId": d.Id}).Expect(t, http.StatusOK)
	star := res.Data()
	if star["documentId"] != d.Id || star["collectionId"] != nil || star["index"] == nil {
		t.Fatalf("unexpected star %v", star)
	}
	if p := res.JSON["policies"].([]any)[0].(map[string]any); p["id"] != star["id"] || p["abilities"].(map[string]any)["update"] != true {
		t.Fatalf("unexpected policy %v", p)
	}
	if f.count(t, "events", dbx.HashExp{"name": "stars.create", "modelId": star["id"].(string)}) != 1 {
		t.Fatal("expected a stars.create event")
	}

	// Starring again returns the same star; a new star goes first.
	again := member.Post("/api/stars.create", map[string]any{"documentId": "doc-" + d.GetString("urlId")}).Expect(t, http.StatusOK).Data()
	if again["id"] != star["id"] {
		t.Fatalf("expected the same star, got %v", again)
	}
	c := member.Post("/api/stars.create", map[string]any{"collectionId": f.open.Id}).Expect(t, http.StatusOK).Data()
	if c["collectionId"] != f.open.Id || c["documentId"] != nil || c["index"].(string) >= star["index"].(string) {
		t.Fatalf("unexpected collection star %v after %v", c, star)
	}

	// A document or collection the user cannot read cannot be starred.
	member.Post("/api/stars.create", map[string]any{"collectionId": f.closed.Id}).Expect(t, http.StatusForbidden)
	member.Post("/api/stars.create", map[string]any{"documentId": f.doc(t, f.closed, f.admin, nil).Id}).Expect(t, http.StatusForbidden)
	member.Post("/api/stars.create", map[string]any{"documentId": "0b4f1c1e-0000-4000-8000-000000000001"}).Expect(t, http.StatusForbidden)

	// should require authentication
	f.anonymous(t, "/api/stars.create")
}

func TestStarsList(t *testing.T) {
	f := setup(t)

	// should list users stars
	other := f.star(t, f.admin, f.doc(t, f.open, f.admin, nil), "a")
	d := f.doc(t, f.open, f.member, nil)
	star := f.star(t, f.member, d, "a")
	res := f.as(t, f.member).Post("/api/stars.list", nil).Expect(t, http.StatusOK)
	data := res.JSON["data"].(map[string]any)
	if got := ids(data["stars"]); !slices.Equal(got, []string{star.Id}) {
		t.Fatalf("expected only the member's star, got %v (not %s)", got, other.Id)
	}
	if got := ids(data["documents"]); !slices.Equal(got, []string{d.Id}) {
		t.Fatalf("unexpected documents %v", got)
	}
	if got := ids(res.JSON["policies"]); !slices.Equal(got, []string{d.Id, star.Id}) {
		t.Fatalf("unexpected policies %v", got)
	}
	if _, ok := res.JSON["pagination"].(map[string]any)["total"]; ok {
		t.Fatal("stars.list does not count its results")
	}

	// should return a starred draft
	draft := f.draft(t, nil, f.member)
	f.app.Delete(star)
	starred := f.star(t, f.member, draft, "a")
	data = f.as(t, f.member).Post("/api/stars.list", nil).Expect(t, http.StatusOK).JSON["data"].(map[string]any)
	if !slices.Equal(ids(data["stars"]), []string{starred.Id}) || !slices.Equal(ids(data["documents"]), []string{draft.Id}) {
		t.Fatalf("unexpected draft stars %v", data)
	}

	// should require authentication
	f.anonymous(t, "/api/stars.list")
}

// Stars made before indexes existed get one on stars.list (starIndexing):
// the stars of the most recently updated documents first, after any
// indexed star before them. Documents outside the default scope, such as
// drafts, are not ranked and sort first.
func TestStarsListIndexesStars(t *testing.T) {
	f := setup(t)

	// Created newest first, so that only updatedAt gives the order.
	newer := f.doc(t, f.open, f.member, nil)
	older := f.doc(t, f.open, f.member, nil)
	draft := f.draft(t, f.open, f.member)
	f.touch(t, newer, "2025-01-01 00:00:00.000Z")
	f.touch(t, older, "2024-01-01 00:00:00.000Z")
	f.touch(t, draft, "2023-01-01 00:00:00.000Z")
	a := f.star(t, f.member, older, "")
	b := f.star(t, f.member, newer, "")
	c := f.star(t, f.member, draft, "")
	before := f.find(t, "stars", a.Id).GetString("updatedAt")

	data := f.as(t, f.member).Post("/api/stars.list", nil).Expect(t, http.StatusOK).JSON["data"].(map[string]any)
	indexes := map[string]string{}
	for _, s := range data["stars"].([]any) {
		s := s.(map[string]any)
		indexes[s["id"].(string)], _ = s["index"].(string)
	}
	if indexes[a.Id] == "" || indexes[b.Id] == "" || indexes[b.Id] >= indexes[a.Id] {
		t.Fatalf("expected the newer document's star first, got %v", indexes)
	}
	if indexes[c.Id] == "" || indexes[c.Id] >= indexes[b.Id] {
		t.Fatalf("expected the draft's star before the ranked ones, got %v", indexes)
	}
	stored := f.find(t, "stars", a.Id)
	if stored.GetString("index") != indexes[a.Id] || stored.GetString("updatedAt") != before {
		t.Fatalf("expected a silent save of the index, got %v", stored)
	}
	if f.count(t, "events", dbx.HashExp{"name": "stars.update"}) != 0 {
		t.Fatal("indexing is not audited")
	}
}

func TestStarsUpdate(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)

	// should fail with status 400 bad request when id is missing
	member.Post("/api/stars.update", nil).Expect(t, http.StatusBadRequest)

	// should succeed with status 200 ok
	star := f.star(t, f.member, f.doc(t, f.open, f.member, nil), "a")
	member.Post("/api/stars.update", map[string]any{"id": star.Id}).Expect(t, http.StatusBadRequest)
	data := member.Post("/api/stars.update", map[string]any{"id": star.Id, "index": "i"}).Expect(t, http.StatusOK).Data()
	if data["id"] != star.Id || data["index"] != "i" {
		t.Fatalf("unexpected star %v", data)
	}

	// Only the owner may move a star; a missing one is refused the same way.
	f.as(t, f.admin).Post("/api/stars.update", map[string]any{"id": star.Id, "index": "j"}).Expect(t, http.StatusForbidden)
	member.Post("/api/stars.update", map[string]any{"id": "0b4f1c1e-0000-4000-8000-000000000001", "index": "j"}).Expect(t, http.StatusForbidden)
	f.anonymous(t, "/api/stars.update")
}

func TestStarsDelete(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)

	// should fail with status 400 bad request when id is missing
	member.Post("/api/stars.delete", nil).Expect(t, http.StatusBadRequest)

	// should delete users star
	star := f.star(t, f.member, f.doc(t, f.open, f.member, nil), "a")
	f.as(t, f.admin).Post("/api/stars.delete", map[string]any{"id": star.Id}).Expect(t, http.StatusForbidden)
	res := member.Post("/api/stars.delete", map[string]any{"id": star.Id}).Expect(t, http.StatusOK)
	if res.JSON["success"] != true || f.count(t, "stars", dbx.HashExp{"id": star.Id}) != 0 {
		t.Fatalf("expected the star deleted, got %v", res.JSON)
	}
	if f.count(t, "events", dbx.HashExp{"name": "stars.delete", "modelId": star.Id}) != 1 {
		t.Fatal("expected a stars.delete event")
	}

	// should require authentication
	f.anonymous(t, "/api/stars.delete")
}
