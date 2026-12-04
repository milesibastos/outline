package documents_test

import (
	"net/http"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// These are the shareId tests of #documents.info and #documents.search in
// server/routes/api/documents/documents.test.ts.

// share publishes a share of the document by the admin, with extra columns.
func (f *fixture) share(t *testing.T, d *core.Record, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{
		"teamId": f.team.Id, "userId": f.admin.Id, "documentId": d.Id, "published": true,
	}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "shares", data)
}

// nest stores the collection's structure as parent with children under it.
func (f *fixture) nest(t *testing.T, c, parent *core.Record, children ...*core.Record) {
	t.Helper()
	nodes := make([]map[string]any, len(children))
	for i, d := range children {
		nodes[i] = map[string]any{"id": d.Id, "title": d.GetString("title"), "url": "/doc/x-" + d.GetString("urlId"), "children": []any{}}
	}
	c.Set("documentStructure", []map[string]any{{
		"id": parent.Id, "title": parent.GetString("title"), "url": "/doc/x-" + parent.GetString("urlId"), "children": nodes,
	}})
	if err := f.app.Save(c); err != nil {
		t.Fatal(err)
	}
}

func TestInfoWithShareID(t *testing.T) {
	f := setup(t)
	anon := testutil.Anonymous(t, f.handler)
	doc := f.doc(t, f.open, f.admin, "Shared", nil)
	share := f.share(t, doc, nil)

	// Without a session: the public form, without its members' fields or
	// policies.
	res := anon.Post("/api/documents.info", map[string]any{"shareId": share.Id}).Expect(t, http.StatusOK)
	data := res.Data()
	if data["id"] != doc.Id || data["createdBy"] != nil || data["updatedBy"] != nil || data["collectionId"] != nil {
		t.Fatalf("unexpected public document %v", data)
	}
	if _, ok := res.JSON["policies"]; ok {
		t.Fatalf("expected no policies, got %v", res.JSON["policies"])
	}

	// With a session that can read it: the member's form and policies.
	res = f.as(t, f.admin).Post("/api/documents.info", map[string]any{"shareId": share.Id}).Expect(t, http.StatusOK)
	data = res.Data()
	createdBy, _ := data["createdBy"].(map[string]any)
	if data["id"] != doc.Id || createdBy["id"] != f.admin.Id {
		t.Fatalf("unexpected member document %v", data)
	}
	policies, _ := res.JSON["policies"].([]any)
	if len(policies) != 1 || policies[0].(map[string]any)["abilities"].(map[string]any)["update"] != true {
		t.Fatalf("expected update in policies, got %v", res.JSON["policies"])
	}

	// A member who cannot read the collection gets the public form.
	secret := f.doc(t, f.closed, f.admin, "Secret", nil)
	f.closed.Set("sharing", true)
	if err := f.app.Save(f.closed); err != nil {
		t.Fatal(err)
	}
	data = f.as(t, f.member).Post("/api/documents.info", map[string]any{"shareId": f.share(t, secret, nil).Id}).Expect(t, http.StatusOK).Data()
	if data["id"] != secret.Id || data["createdBy"] != nil {
		t.Fatalf("unexpected document %v", data)
	}

	// A draft shared by its creator.
	draft := f.doc(t, nil, f.admin, "Draft", map[string]any{"publishedAt": ""})
	data = f.as(t, f.admin).Post("/api/documents.info", map[string]any{"shareId": f.share(t, draft, nil).Id}).Expect(t, http.StatusOK).Data()
	if data["id"] != draft.Id {
		t.Fatalf("unexpected draft %v", data)
	}

	// The shareId must be a uuid or a share slug.
	res = anon.Post("/api/documents.info", map[string]any{"shareId": "share_id"}).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "shareId: Must be a valid UUID or share slug" {
		t.Fatalf("unexpected message %v", res.JSON["message"])
	}

	// An id alone still needs a session, once the body is valid.
	anon.Post("/api/documents.info", map[string]any{"id": doc.Id}).Expect(t, http.StatusUnauthorized)
	anon.Post("/api/documents.info", map[string]any{}).Expect(t, http.StatusBadRequest)
}

func TestInfoWithShareIDChildDocuments(t *testing.T) {
	f := setup(t)
	anon := testutil.Anonymous(t, f.handler)
	parent := f.doc(t, f.open, f.admin, "Parent", nil)
	child := f.doc(t, f.open, f.admin, "Child", map[string]any{"parentDocumentId": parent.Id})
	another := f.doc(t, f.open, f.admin, "Another", nil)
	f.nest(t, f.open, parent, child)
	share := f.share(t, parent, map[string]any{"includeChildDocuments": true, "urlId": "handbook"})
	testutil.Save(t, f.app, "relationships", map[string]any{
		"userId": f.admin.Id, "documentId": parent.Id, "reverseDocumentId": child.Id, "type": "backlink",
	})
	testutil.Save(t, f.app, "relationships", map[string]any{
		"userId": f.admin.Id, "documentId": parent.Id, "reverseDocumentId": another.Id, "type": "backlink",
	})

	// API version 2 wraps the document, by the share's id or urlId.
	for _, id := range []string{share.Id, "handbook"} {
		data := anon.Post("/api/documents.info", map[string]any{"shareId": id, "id": parent.Id, "apiVersion": 2}).Expect(t, http.StatusOK).Data()
		document, _ := data["document"].(map[string]any)
		if document["id"] != parent.Id || document["createdBy"] != nil {
			t.Fatalf("unexpected document %v", data)
		}

		// Only backlinks from the shared tree.
		if backlinks, _ := document["backlinkIds"].([]any); len(backlinks) != 1 || backlinks[0] != child.Id {
			t.Fatalf("expected the child's backlink only, got %v", document["backlinkIds"])
		}
	}

	data := anon.Post("/api/documents.info", map[string]any{"shareId": share.Id, "id": child.Id, "apiVersion": 2}).Expect(t, http.StatusOK).Data()
	if document, _ := data["document"].(map[string]any); document["id"] != child.Id {
		t.Fatalf("unexpected document %v", data)
	}
	anon.Post("/api/documents.info", map[string]any{"shareId": share.Id, "id": another.Id, "apiVersion": 2}).Expect(t, http.StatusForbidden)
}

func TestInfoWithShareIDRefused(t *testing.T) {
	f := setup(t)
	anon := testutil.Anonymous(t, f.handler)
	info := func(share *core.Record, status int) {
		t.Helper()
		anon.Post("/api/documents.info", map[string]any{"shareId": share.Id}).Expect(t, status)
	}

	// Sharing disabled for the collection, then for the team.
	doc := f.doc(t, f.open, f.admin, "Doc", nil)
	share := f.share(t, doc, nil)
	f.open.Set("sharing", false)
	if err := f.app.Save(f.open); err != nil {
		t.Fatal(err)
	}
	info(share, http.StatusForbidden)
	f.open.Set("sharing", true)
	if err := f.app.Save(f.open); err != nil {
		t.Fatal(err)
	}
	f.team.Set("sharing", false)
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	info(share, http.StatusForbidden)
	f.team.Set("sharing", true)
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}

	// A revoked share, and a share of an archived document.
	revoked := f.share(t, f.doc(t, f.open, f.admin, "Revoked", nil), map[string]any{"revokedAt": types.NowDateTime()})
	info(revoked, http.StatusNotFound)
	archived := f.share(t, f.doc(t, f.open, f.admin, "Archived", map[string]any{"archivedAt": types.NowDateTime()}), nil)
	info(archived, http.StatusNotFound)
}

func TestSearchWithShareID(t *testing.T) {
	f := setup(t)
	anon := testutil.Anonymous(t, f.handler)
	parent := f.doc(t, f.open, f.admin, "search term", map[string]any{"text": "parent"})
	childA := f.doc(t, f.open, f.admin, "search term", map[string]any{"text": "childA", "parentDocumentId": parent.Id, "popularityScore": 100})
	childB := f.doc(t, f.open, f.admin, "search term", map[string]any{"text": "childB", "parentDocumentId": parent.Id})
	f.doc(t, f.open, f.admin, "search term", map[string]any{"text": "should not be found"})
	f.nest(t, f.open, parent, childA, childB)
	share := f.share(t, parent, map[string]any{"includeChildDocuments": true, "urlId": "abc123", "showLastUpdated": true})

	ids := func(res testutil.Response) []string {
		t.Helper()
		var out []string
		for _, item := range res.JSON["data"].([]any) {
			out = append(out, item.(map[string]any)["document"].(map[string]any)["id"].(string))
		}
		return out
	}

	// Only the shared tree is searched, in its public form without
	// policies.
	res := anon.Post("/api/documents.search", map[string]any{"query": "search term", "shareId": "abc123"}).Expect(t, http.StatusOK)
	if got := ids(res); len(got) != 3 {
		t.Fatalf("expected the 3 shared documents, got %v", got)
	}
	if res.JSON["policies"] != nil {
		t.Fatalf("expected null policies, got %v", res.JSON["policies"])
	}

	// Without the popularity boost, documents that match alike rank alike,
	// and public results leave out updatedAt, whatever showLastUpdated.
	var rankings []any
	for _, item := range res.JSON["data"].([]any) {
		result := item.(map[string]any)
		rankings = append(rankings, result["ranking"])
		if _, ok := result["document"].(map[string]any)["updatedAt"]; ok {
			t.Fatalf("expected no updatedAt in public results, got %v", result["document"])
		}
	}
	if rankings[0] != rankings[1] || rankings[1] != rankings[2] {
		t.Fatalf("expected equal rankings without the popularity boost, got %v", rankings)
	}

	// A documentId filter, or the legacy parameter, keeps to its subtree.
	for _, body := range []map[string]any{
		{"query": "search term", "shareId": "abc123", "filters": []any{map[string]any{"field": "documentId", "operator": "eq", "value": childA.Id}}},
		{"query": "search term", "shareId": "abc123", "documentId": childA.Id},
	} {
		if got := ids(anon.Post("/api/documents.search", body).Expect(t, http.StatusOK)); len(got) != 1 || got[0] != childA.Id {
			t.Fatalf("expected childA only, got %v", got)
		}
	}

	// The search is recorded under the share.
	var recorded int
	if err := f.app.DB().Select("count(*)").From("search_queries").AndWhere(dbx.HashExp{"shareId": share.Id, "userId": ""}).Row(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded == 0 {
		t.Fatal("expected the share's search recorded")
	}
}

func TestSearchWithShareIDDrafts(t *testing.T) {
	f := setup(t)
	draft := f.doc(t, f.open, f.admin, "test", map[string]any{"publishedAt": "", "text": "test"})
	share := f.share(t, draft, map[string]any{"includeChildDocuments": true})
	res := f.as(t, f.admin).Post("/api/documents.search", map[string]any{"shareId": share.Id, "statusFilter": []any{"draft"}, "query": "test"}).Expect(t, http.StatusOK)
	if data := res.JSON["data"].([]any); len(data) != 0 {
		t.Fatalf("expected no drafts, got %v", data)
	}
}

func TestSearchWithShareIDWithoutChildDocuments(t *testing.T) {
	f := setup(t)
	share := f.share(t, f.doc(t, f.open, f.admin, "search term", nil), nil)
	testutil.Anonymous(t, f.handler).Post("/api/documents.search", map[string]any{"query": "search term", "shareId": share.Id}).Expect(t, http.StatusBadRequest)
	testutil.Anonymous(t, f.handler).Post("/api/documents.search", map[string]any{"query": "search term"}).Expect(t, http.StatusUnauthorized)
}
