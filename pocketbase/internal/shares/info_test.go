package shares_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// --- shares.info -----------------------------------------------------------

func TestInfoValidates(t *testing.T) {
	f := setup(t)
	c := f.as(t, f.member)
	expectMessage(t, c.Post("/api/shares.info", nil).Expect(t, http.StatusBadRequest),
		"body: one of id, collectionId, or documentId is required")
	expectMessage(t, c.Post("/api/shares.info", map[string]any{"documentId": "foo"}).Expect(t, http.StatusBadRequest),
		"documentId: Must be a valid UUID or slug")
	expectMessage(t, c.Post("/api/shares.info", map[string]any{"id": "Foo!"}).Expect(t, http.StatusBadRequest),
		"id: Must be a valid UUID or share slug")
	f.as(t, nil).Post("/api/shares.info", map[string]any{"documentId": f.doc(t, f.open, f.member, nil).Id}).Expect(t, http.StatusUnauthorized)
}

func TestInfoByDocumentInAPrivateCollectionIsRefused(t *testing.T) {
	f := setup(t)
	private := f.collection(t, f.admin, "Private", "")
	d := f.doc(t, private, f.admin, nil)
	f.share(t, f.admin, map[string]any{"documentId": d.Id})
	f.as(t, f.member).Post("/api/shares.info", map[string]any{"documentId": d.Id}).Expect(t, http.StatusForbidden)
}

func TestInfoByID(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, map[string]any{"title": "Shared"})
	s := f.share(t, f.member, map[string]any{"documentId": d.Id, "lastAccessedAt": types.NowDateTime()})

	res := f.as(t, f.member).Post("/api/shares.info", map[string]any{"id": s.Id}).Expect(t, http.StatusOK)
	shares := shareList(res)
	if len(shares) != 1 || shares[0]["id"] != s.Id {
		t.Fatalf("shares = %v", shares)
	}
	if by, _ := shares[0]["createdBy"].(map[string]any); by["id"] != f.member.Id {
		t.Fatalf("a viewer with access sees the sharer: %v", shares[0]["createdBy"])
	}
	if _, ok := shares[0]["lastAccessedAt"]; ok {
		t.Fatal("lastAccessedAt is only for admins")
	}

	// A member who can read the document gets it as a member does.
	doc := res.Data()["document"].(map[string]any)
	if doc["id"] != d.Id || doc["collectionId"] != f.open.Id {
		t.Fatalf("document = %v", doc)
	}
	if len(policies(res)) != 1 {
		t.Fatalf("policies = %v", res.JSON["policies"])
	}

	// Admins of the owning team see when it was last accessed.
	res = f.as(t, f.admin).Post("/api/shares.info", map[string]any{"id": s.Id}).Expect(t, http.StatusOK)
	if shareList(res)[0]["lastAccessedAt"] == nil {
		t.Fatal("admins see lastAccessedAt")
	}
}

func TestInfoForAnAnonymousViewer(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, map[string]any{"title": "Shared"})
	s := f.share(t, f.member, map[string]any{"documentId": d.Id, "lastAccessedAt": types.NowDateTime()})

	for name, user := range map[string]any{"anonymous": nil, "stranger": f.stranger} {
		t.Run(name, func(t *testing.T) {
			c := f.as(t, nil)
			if user != nil {
				c = f.as(t, f.stranger)
			}
			res := c.Post("/api/shares.info", map[string]any{"id": s.Id}).Expect(t, http.StatusOK)
			share := shareList(res)[0]
			if _, ok := share["createdBy"]; ok {
				t.Fatal("the sharer is not shown to people without access")
			}
			if _, ok := share["lastAccessedAt"]; ok {
				t.Fatal("lastAccessedAt is only for admins of the owning team")
			}
			doc := res.Data()["document"].(map[string]any)
			for _, key := range []string{"collectionId", "createdBy", "updatedAt", "parentDocumentId"} {
				if _, ok := doc[key]; ok {
					t.Fatalf("public document has %s: %v", key, doc)
				}
			}
			if doc["id"] != d.Id || doc["title"] != "Shared" {
				t.Fatalf("document = %v", doc)
			}
			team := res.Data()["team"].(map[string]any)
			if _, ok := team["name"]; ok {
				t.Fatalf("the team's branding is private: %v", team)
			}
		})
	}
}

func TestInfoByURLIDAndChildDocument(t *testing.T) {
	f := setup(t)
	parent := f.doc(t, f.open, f.member, nil)
	child := f.doc(t, f.open, f.member, map[string]any{"parentDocumentId": parent.Id})
	other := f.doc(t, f.open, f.member, nil)
	s := f.share(t, f.member, map[string]any{"documentId": parent.Id, "urlId": "handbook", "includeChildDocuments": true, "showLastUpdated": true})

	c := f.as(t, nil)
	res := c.Post("/api/shares.info", map[string]any{"id": "handbook", "documentId": child.Id}).Expect(t, http.StatusOK)
	if res.Data()["document"].(map[string]any)["id"] != child.Id {
		t.Fatalf("document = %v", res.Data()["document"])
	}
	if _, ok := res.Data()["document"].(map[string]any)["updatedAt"]; !ok {
		t.Fatal("showLastUpdated includes updatedAt")
	}
	tree := res.Data()["sharedTree"].(map[string]any)
	if tree["id"] != parent.Id || len(tree["children"].([]any)) != 1 {
		t.Fatalf("sharedTree = %v", tree)
	}
	if shareList(res)[0]["url"] != "http://outline.test/s/handbook" {
		t.Fatalf("url = %v", shareList(res)[0]["url"])
	}

	// Documents outside the shared tree are refused.
	c.Post("/api/shares.info", map[string]any{"id": s.Id, "documentId": other.Id}).Expect(t, http.StatusForbidden)
	c.Post("/api/shares.info", map[string]any{"id": s.Id, "collectionId": f.open.Id}).Expect(t, http.StatusForbidden)
}

func TestInfoOfUnavailableShares(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, nil)
	past := types.NowDateTime().AddDate(0, 0, -1)
	c := f.as(t, nil)
	for name, extra := range map[string]map[string]any{
		"unpublished": {"published": false},
		"revoked":     {"revokedAt": types.NowDateTime()},
		"expired":     {"expiresAt": past},
	} {
		extra["documentId"] = d.Id
		s := f.share(t, f.member, extra)
		if res := c.Post("/api/shares.info", map[string]any{"id": s.Id}); res.Code != http.StatusNotFound {
			t.Fatalf("%s: status = %d", name, res.Code)
		}
	}

	s := f.share(t, f.member, map[string]any{"documentId": d.Id})
	f.open.Set("sharing", false)
	if err := f.app.Save(f.open); err != nil {
		t.Fatal(err)
	}
	c.Post("/api/shares.info", map[string]any{"id": s.Id}).Expect(t, http.StatusForbidden)

	// Shared drafts outside a collection only need the team to allow it.
	draft := f.share(t, f.member, map[string]any{"documentId": f.doc(t, nil, f.member, map[string]any{"publishedAt": ""}).Id})
	c.Post("/api/shares.info", map[string]any{"id": draft.Id}).Expect(t, http.StatusOK)

	// urlIds are looked up in the request's workspace.
	f.share(t, f.stranger, map[string]any{"documentId": f.doc(t, nil, f.stranger, nil).Id, "urlId": "elsewhere"})
	c.Post("/api/shares.info", map[string]any{"id": "elsewhere"}).Expect(t, http.StatusNotFound)
}

func TestInfoOfACollectionShare(t *testing.T) {
	f := setup(t)
	f.open.Set("sort", map[string]any{"field": "title", "direction": "asc"})
	if err := f.app.Save(f.open); err != nil {
		t.Fatal(err)
	}
	b := f.doc(t, f.open, f.member, map[string]any{"title": "B"})
	a := f.doc(t, f.open, f.member, map[string]any{"title": "A"})
	s := f.share(t, f.member, map[string]any{"outlineCollectionId": f.open.Id, "includeChildDocuments": true})

	res := f.as(t, nil).Post("/api/shares.info", map[string]any{"id": s.Id, "documentId": b.Id}).Expect(t, http.StatusOK)
	tree := res.Data()["sharedTree"].(map[string]any)
	children := tree["children"].([]any)
	if tree["type"] != "collection" || len(children) != 2 || children[0].(map[string]any)["id"] != a.Id {
		t.Fatalf("sharedTree = %v", tree)
	}
	collection := res.Data()["collection"].(map[string]any)
	if collection["id"] != f.open.Id || collection["permission"] != nil {
		t.Fatalf("collection = %v", collection)
	}
	if _, ok := collection["permission"]; ok {
		t.Fatal("public collections leave out member fields")
	}
	if res.Data()["document"].(map[string]any)["id"] != b.Id {
		t.Fatalf("document = %v", res.Data()["document"])
	}
}

func TestInfoOfAnEmptyCollectionShare(t *testing.T) {
	f := setup(t)
	empty := f.collection(t, f.admin, "Empty", "read_write")
	s := f.share(t, f.admin, map[string]any{"outlineCollectionId": empty.Id})
	res := f.as(t, nil).Post("/api/shares.info", map[string]any{"id": s.Id}).Expect(t, http.StatusOK)
	tree, _ := res.Data()["sharedTree"].(map[string]any)
	if children, ok := tree["children"].([]any); !ok || len(children) != 0 {
		t.Fatalf("sharedTree = %v", res.Data()["sharedTree"])
	}
}

func TestInfoPublicContent(t *testing.T) {
	f := setup(t)
	attachment := "11111111-2222-4333-8444-555555555555"
	f.attachment(t, attachment, "uploads/a/b/image.png")
	doc := `{"type":"doc","content":[{"type":"paragraph","content":[` +
		`{"type":"text","text":"x","marks":[{"type":"comment","attrs":{"id":"c1"}},{"type":"link","attrs":{"href":"/doc/other-abc"}}]}]},` +
		`{"type":"image","attrs":{"src":"/api/attachments.redirect?id=` + attachment + `"}}]}`
	d := f.doc(t, f.open, f.member, map[string]any{"content": json.RawMessage(doc)})
	s := f.share(t, f.member, map[string]any{"documentId": d.Id})

	c := f.as(t, nil)
	c.Header.Set("x-api-version", "3")
	res := c.Post("/api/shares.info", map[string]any{"id": s.Id}).Expect(t, http.StatusOK)
	data, _ := json.Marshal(res.Data()["document"].(map[string]any)["data"])
	got := string(data)
	if strings.Contains(got, `"comment"`) {
		t.Fatalf("comment marks are removed: %s", got)
	}
	if !strings.Contains(got, `"/s/`+s.Id+`/doc/other-abc"`) {
		t.Fatalf("internal links stay in the share: %s", got)
	}
	if !strings.Contains(got, "http://outline.test/api/files.get?sig=") {
		t.Fatalf("attachments are signed: %s", got)
	}
}

func TestInfoReturnsNoContentWithoutAShare(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, nil)
	res := f.as(t, f.member).Post("/api/shares.info", map[string]any{"documentId": d.Id}).Expect(t, http.StatusNoContent)
	if res.Body.Len() != 0 {
		t.Fatalf("body = %s", res.Body.String())
	}
}

func TestInfoByDocument(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, nil)
	s := f.share(t, f.member, map[string]any{"documentId": d.Id})
	res := f.as(t, f.member).Post("/api/shares.info", map[string]any{"documentId": d.Id}).Expect(t, http.StatusOK)
	shares := shareList(res)
	if len(shares) != 1 || shares[0]["id"] != s.Id || shares[0]["published"] != true {
		t.Fatalf("shares = %v", shares)
	}
}

// Slugs and uppercase uuids name the same shares, collections and documents
// as their ids.
func TestInfoResolvesSlugsAndUppercaseIDs(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, nil)
	s := f.share(t, f.member, map[string]any{"documentId": d.Id})
	c := f.as(t, f.member)
	for _, documentID := range []string{strings.ToUpper(d.Id), "doc-" + d.GetString("urlId")} {
		res := c.Post("/api/shares.info", map[string]any{"documentId": documentID}).Expect(t, http.StatusOK)
		if got := ids(shareList(res)); len(got) != 1 || got[0] != s.Id {
			t.Fatalf("%s: shares = %v", documentID, got)
		}
	}
	res := f.as(t, nil).Post("/api/shares.info", map[string]any{"id": strings.ToUpper(s.Id)}).Expect(t, http.StatusOK)
	if got := ids(shareList(res)); len(got) != 1 || got[0] != s.Id {
		t.Fatalf("shares = %v", got)
	}

	cs := f.share(t, f.member, map[string]any{"outlineCollectionId": f.open.Id, "includeChildDocuments": true})
	slug := "open-" + f.open.GetString("urlId")
	f.as(t, nil).Post("/api/shares.info", map[string]any{"id": cs.Id, "collectionId": slug}).Expect(t, http.StatusOK)
	res = c.Post("/api/shares.info", map[string]any{"collectionId": slug}).Expect(t, http.StatusOK)
	if got := ids(shareList(res)); len(got) != 1 || got[0] != cs.Id {
		t.Fatalf("shares = %v", got)
	}
}

func TestInfoReturnsTheParentShare(t *testing.T) {
	f := setup(t)
	parent := f.doc(t, f.open, f.member, nil)
	child := f.doc(t, f.open, f.member, map[string]any{"parentDocumentId": parent.Id})
	c := f.as(t, f.member)

	// The parent's share does not include children.
	f.share(t, f.member, map[string]any{"documentId": parent.Id, "includeChildDocuments": false})
	if res := c.Post("/api/shares.info", map[string]any{"documentId": child.Id}); res.Code != http.StatusNoContent {
		t.Fatalf("status = %d", res.Code)
	}

	inherited := f.share(t, f.member, map[string]any{"documentId": parent.Id, "includeChildDocuments": true})
	res := c.Post("/api/shares.info", map[string]any{"documentId": child.Id}).Expect(t, http.StatusOK)
	if got := ids(shareList(res)); len(got) != 1 || got[0] != inherited.Id || len(policies(res)) != 1 {
		t.Fatalf("shares = %v", got)
	}

	own := f.share(t, f.member, map[string]any{"documentId": child.Id})
	res = c.Post("/api/shares.info", map[string]any{"documentId": child.Id}).Expect(t, http.StatusOK)
	got := ids(shareList(res))
	if len(got) != 2 || got[0] != own.Id || got[1] != inherited.Id {
		t.Fatalf("shares = %v", got)
	}
	for id, p := range policies(res) {
		if p["update"] != true {
			t.Fatalf("policy of %s = %v", id, p)
		}
	}

	// A collection share comes before a parent document's.
	collection := f.share(t, f.member, map[string]any{"outlineCollectionId": f.open.Id})
	got = ids(shareList(c.Post("/api/shares.info", map[string]any{"documentId": child.Id}).Expect(t, http.StatusOK)))
	if len(got) != 2 || got[1] != collection.Id {
		t.Fatalf("shares = %v", got)
	}
}

// --- shares.sitemap --------------------------------------------------------

func TestSitemap(t *testing.T) {
	f := setup(t)
	for _, id := range []string{"", "Foo!"} {
		res := f.get(t, "/api/shares.sitemap?id="+id)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "id: Must be a valid UUID or share slug") {
			t.Fatalf("id %q: %d %s", id, res.Code, res.Body.String())
		}
	}

	parent := f.doc(t, f.open, f.member, nil)
	child := f.doc(t, f.open, f.member, map[string]any{"parentDocumentId": parent.Id})
	s := f.share(t, f.member, map[string]any{"documentId": parent.Id, "includeChildDocuments": true, "allowIndexing": true})
	res := f.get(t, "/api/shares.sitemap?id="+s.Id)
	if res.Code != http.StatusOK || !strings.Contains(res.Header().Get("Content-Type"), "application/xml") {
		t.Fatalf("%d %s", res.Code, res.Header().Get("Content-Type"))
	}
	want := "<loc>http://outline.test/s/" + s.Id + urls.DocumentPath(child.GetString("title"), child.GetString("urlId")) + "</loc>"
	if !strings.Contains(res.Body.String(), want) {
		t.Fatalf("sitemap lacks %s:\n%s", want, res.Body.String())
	}

	hidden := f.share(t, f.member, map[string]any{"documentId": parent.Id, "allowIndexing": false})
	if res := f.get(t, "/api/shares.sitemap?id="+hidden.Id); res.Code != http.StatusNotFound {
		t.Fatalf("status = %d", res.Code)
	}
}
