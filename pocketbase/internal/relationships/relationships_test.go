package relationships_test

import (
	"net/http"
	"slices"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/relationships"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

type fixture struct {
	app                   core.App
	handler               http.Handler
	admin, user, outsider *core.Record
	open                  *core.Record
	docs                  []*core.Record
	rels                  []*core.Record
}

// setup mirrors relationships.test.ts: three documents of the admin's,
// linked 0 -> 1 (backlink), 1 -> 2 (similar) and 2 -> 0 (backlink).
func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	relationships.Register(app, service.Deps{Content: stub, Collab: stub}.WithDefaults(app))
	team := testutil.Team(t, app, "Acme")
	f := &fixture{app: app, handler: testutil.Handler(t, app)}
	f.admin = testutil.User(t, app, team, "admin@acme.test", "admin")
	f.user = testutil.User(t, app, team, "user@acme.test", "member")
	f.outsider = testutil.User(t, app, testutil.Team(t, app, "Other"), "out@other.test", "member")
	f.open = testutil.Collection(t, app, f.admin, "Open", "read_write")
	for _, title := range []string{"Zero", "One", "Two"} {
		f.docs = append(f.docs, testutil.Document(t, app, f.open, f.admin, title, nil))
	}
	f.rels = []*core.Record{
		f.link(t, f.docs[0], f.docs[1], "backlink"),
		f.link(t, f.docs[1], f.docs[2], "similar"),
		f.link(t, f.docs[2], f.docs[0], "backlink"),
	}
	return f
}

// link is buildRelationship.
func (f *fixture) link(t *testing.T, doc, reverse *core.Record, kind string) *core.Record {
	return testutil.Save(t, f.app, "relationships", map[string]any{
		"userId": f.admin.Id, "documentId": doc.Id, "reverseDocumentId": reverse.Id, "type": kind,
	})
}

func (f *fixture) as(t *testing.T, u *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, u)
}

func ids(items []any) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.(map[string]any)["id"].(string)
	}
	slices.Sort(out)
	return out
}

func sorted(recs ...*core.Record) []string {
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i] = r.Id
	}
	slices.Sort(out)
	return out
}

func TestRelationshipsInfo(t *testing.T) {
	f := setup(t)
	rel := f.rels[0]

	testutil.Anonymous(t, f.handler).Post("/api/relationships.info", map[string]any{"id": rel.Id}).Expect(t, http.StatusUnauthorized)
	f.as(t, f.user).Post("/api/relationships.info", nil).Expect(t, http.StatusBadRequest)
	f.as(t, f.user).Post("/api/relationships.info", map[string]any{"id": "invalid-uuid"}).ExpectError(t, http.StatusBadRequest, "id: Invalid UUID")
	f.as(t, f.admin).Post("/api/relationships.info", map[string]any{"id": "550e8400-e29b-41d4-a716-446655440000"}).ExpectError(t, http.StatusNotFound, "Resource not found")
	f.as(t, f.outsider).Post("/api/relationships.info", map[string]any{"id": rel.Id}).ExpectError(t, http.StatusForbidden, "Authorization error")

	// should succeed with status 200 ok when user can read the document, and
	// include both documents when user can read both
	for _, u := range []*core.Record{f.admin, f.user} {
		res := f.as(t, u).Post("/api/relationships.info", map[string]any{"id": rel.Id}).Expect(t, http.StatusOK)
		data := res.Data()
		r := data["relationship"].(map[string]any)
		if r["id"] != rel.Id || r["documentId"] != f.docs[0].Id || r["reverseDocumentId"] != f.docs[1].Id || r["type"] != "backlink" {
			t.Fatalf("unexpected relationship %v", r)
		}
		if got := ids(data["documents"].([]any)); !slices.Equal(got, sorted(f.docs[0], f.docs[1])) {
			t.Fatalf("unexpected documents %v", got)
		}
		if got := ids(res.JSON["policies"].([]any)); !slices.Equal(got, sorted(f.docs[0], f.docs[1])) {
			t.Fatalf("unexpected policies %v", got)
		}
	}

	// Both documents must be readable.
	closed := testutil.Collection(t, f.app, f.admin, "Closed", "")
	secret := testutil.Document(t, f.app, closed, f.admin, "Secret", nil)
	f.as(t, f.user).Post("/api/relationships.info", map[string]any{"id": f.link(t, f.docs[0], secret, "backlink").Id}).Expect(t, http.StatusForbidden)
}

func TestRelationshipsList(t *testing.T) {
	f := setup(t)
	admin := f.as(t, f.admin)

	testutil.Anonymous(t, f.handler).Post("/api/relationships.list", map[string]any{}).Expect(t, http.StatusUnauthorized)
	for _, body := range []map[string]any{nil, {"documentId": f.docs[0].Id, "reverseDocumentId": f.docs[1].Id}} {
		admin.Post("/api/relationships.list", body).ExpectError(t, http.StatusBadRequest, "body: One of documentId or reverseDocumentId is required")
	}
	admin.Post("/api/relationships.list", map[string]any{"documentId": "invalid-id"}).Expect(t, http.StatusBadRequest)
	admin.Post("/api/relationships.list", map[string]any{"reverseDocumentId": "invalid-id"}).ExpectError(t, http.StatusBadRequest, "reverseDocumentId: Must be uuid or url slug")
	admin.Post("/api/relationships.list", map[string]any{"documentId": f.docs[0].Id, "type": "nope"}).Expect(t, http.StatusBadRequest)

	// filtered by documentId (or its urlId), type and reverseDocumentId
	for _, c := range []struct {
		body map[string]any
		want []string
	}{
		{map[string]any{"documentId": f.docs[1].Id}, sorted(f.rels[1])},
		{map[string]any{"documentId": f.docs[1].Id, "type": "backlink"}, sorted()},
		{map[string]any{"reverseDocumentId": f.docs[0].Id}, sorted(f.rels[2])},
		{map[string]any{"documentId": f.docs[0].Id, "type": "backlink"}, sorted(f.rels[0])},
		{map[string]any{"documentId": f.docs[0].GetString("urlId")}, sorted(f.rels[0])},
	} {
		data := admin.Post("/api/relationships.list", c.body).Expect(t, http.StatusOK).Data()
		if got := ids(data["relationships"].([]any)); !slices.Equal(got, c.want) {
			t.Fatalf("%v: expected %v, got %v", c.body, c.want, got)
		}
	}

	// should respect pagination
	f.link(t, f.docs[1], f.docs[0], "backlink")
	res := admin.Post("/api/relationships.list", map[string]any{"documentId": f.docs[1].Id, "limit": 1, "offset": 0}).Expect(t, http.StatusOK)
	if got := res.Data()["relationships"].([]any); len(got) != 1 {
		t.Fatalf("expected one relationship, got %v", got)
	}
	if p := res.JSON["pagination"].(map[string]any); p["limit"] != float64(1) || p["offset"] != float64(0) {
		t.Fatalf("unexpected pagination %v", p)
	}

	// should fail with status 404 not found when the anchor document does not exist
	admin.Post("/api/relationships.list", map[string]any{"documentId": "550e8400-e29b-41d4-a716-446655440000"}).Expect(t, http.StatusNotFound)
}

func TestRelationshipsListAccess(t *testing.T) {
	f := setup(t)
	user := f.as(t, f.user)
	closed := testutil.Collection(t, f.app, f.admin, "Closed", "")
	readOnly := testutil.Collection(t, f.app, f.admin, "Read only", "read")
	secret := testutil.Document(t, f.app, closed, f.admin, "Secret", nil)
	visible := testutil.Document(t, f.app, readOnly, f.admin, "Visible", nil)

	// should fail with status 403 forbidden when user cannot read the anchor document
	user.Post("/api/relationships.list", map[string]any{"documentId": secret.Id}).Expect(t, http.StatusForbidden)

	// should only return documents that the user can read, and not disclose
	// them when anchored on reverseDocumentId
	f.link(t, visible, secret, "backlink")
	f.link(t, secret, visible, "backlink")
	for _, key := range []string{"documentId", "reverseDocumentId"} {
		res := user.Post("/api/relationships.list", map[string]any{key: visible.Id}).Expect(t, http.StatusOK)
		data := res.Data()
		if len(data["relationships"].([]any)) != 0 || len(data["documents"].([]any)) != 0 || len(res.JSON["policies"].([]any)) != 0 {
			t.Fatalf("expected nothing disclosed anchored on %s, got %v", key, res.JSON)
		}
	}

	// Drafts are not shared through the collection, so another user's draft
	// in an open collection is not disclosed either.
	draft := testutil.Document(t, f.app, f.open, f.admin, "Draft", map[string]any{"publishedAt": ""})
	f.link(t, draft, visible, "backlink")
	res := user.Post("/api/relationships.list", map[string]any{"reverseDocumentId": visible.Id}).Expect(t, http.StatusOK)
	if data := res.Data(); len(data["relationships"].([]any)) != 0 || len(data["documents"].([]any)) != 0 {
		t.Fatalf("expected the draft not disclosed, got %v", res.JSON)
	}
	res = f.as(t, f.admin).Post("/api/relationships.list", map[string]any{"reverseDocumentId": visible.Id}).Expect(t, http.StatusOK)
	if got := ids(res.Data()["documents"].([]any)); !slices.Contains(got, draft.Id) {
		t.Fatalf("expected the author to see their draft, got %v", got)
	}

	// A member of the private collection reads both, with a policy per
	// document and relationship.
	testutil.Save(t, f.app, "user_permissions", map[string]any{
		"userId": f.admin.Id, "outlineCollectionId": closed.Id, "permission": "admin", "createdById": f.admin.Id,
	})
	res = f.as(t, f.admin).Post("/api/relationships.list", map[string]any{"documentId": visible.Id}).Expect(t, http.StatusOK)
	if got := ids(res.Data()["documents"].([]any)); !slices.Equal(got, sorted(secret)) || len(res.JSON["policies"].([]any)) != 2 {
		t.Fatalf("unexpected admin list %v", res.JSON)
	}
}
