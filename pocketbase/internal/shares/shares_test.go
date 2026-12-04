package shares_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// These tests port server/routes/api/shares/shares.test.ts.

// --- shares.list -----------------------------------------------------------

func TestListRejectsAnInvalidSort(t *testing.T) {
	f := setup(t)
	res := f.as(t, f.member).Post("/api/shares.list", map[string]any{"sort": "foo"}).Expect(t, http.StatusBadRequest)
	if msg, _ := res.JSON["message"].(string); !strings.HasPrefix(msg, "sort: must be one of id, createdAt, updatedAt,") {
		t.Fatalf("message = %q", msg)
	}
}

func TestListOnlyReturnsTheUsersShares(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, nil)
	f.share(t, f.admin, map[string]any{"documentId": d.Id})
	own := f.share(t, f.member, map[string]any{"documentId": d.Id})

	res := f.as(t, f.member).Post("/api/shares.list", nil).Expect(t, http.StatusOK)
	list := res.List()
	if !slices.Equal(ids(list), []string{own.Id}) {
		t.Fatalf("ids = %v", ids(list))
	}
	if list[0]["documentTitle"] != d.GetString("title") {
		t.Fatalf("documentTitle = %v", list[0]["documentTitle"])
	}
	if _, ok := list[0]["lastAccessedAt"]; ok {
		t.Fatal("lastAccessedAt is only for admins")
	}
}

func TestListReturnsTheUpdatePolicy(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.admin, nil)
	s := f.share(t, f.admin, map[string]any{"documentId": d.Id})
	res := f.as(t, f.admin).Post("/api/shares.list", nil).Expect(t, http.StatusOK)
	if p := policies(res)[s.Id]; p == nil || p["update"] != true || p["revoke"] != true {
		t.Fatalf("policy = %v", p)
	}
}

func TestListFiltersByTitle(t *testing.T) {
	f := setup(t)
	f.share(t, f.member, map[string]any{"documentId": f.doc(t, f.open, f.member, map[string]any{"title": "hardcoded"}).Id})
	match := f.share(t, f.member, map[string]any{"documentId": f.doc(t, f.open, f.member, map[string]any{"title": "test"}).Id})

	res := f.as(t, f.member).Post("/api/shares.list", map[string]any{"query": "test"}).Expect(t, http.StatusOK)
	if !slices.Equal(ids(res.List()), []string{match.Id}) {
		t.Fatalf("ids = %v", ids(res.List()))
	}
	res = f.as(t, f.member).Post("/api/shares.list", map[string]any{"query": "%"}).Expect(t, http.StatusOK)
	if len(res.List()) != 0 {
		t.Fatal("LIKE wildcards are matched literally")
	}
}

func TestListLeavesOutRevokedUnpublishedAndDeleted(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, nil)
	f.share(t, f.member, map[string]any{"documentId": d.Id, "revokedAt": types.NowDateTime()})
	f.share(t, f.member, map[string]any{"documentId": d.Id, "published": false})
	deleted := f.doc(t, f.open, f.member, nil)
	f.share(t, f.member, map[string]any{"documentId": deleted.Id})
	deleted.Set("deletedAt", types.NowDateTime())
	if err := f.app.Save(deleted); err != nil {
		t.Fatal(err)
	}

	res := f.as(t, f.member).Post("/api/shares.list", nil).Expect(t, http.StatusOK)
	if len(res.List()) != 0 {
		t.Fatalf("ids = %v", ids(res.List()))
	}
}

func TestListShowsAdminsEveryShare(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, nil)
	s := f.share(t, f.member, map[string]any{"documentId": d.Id, "lastAccessedAt": types.NowDateTime()})

	// The creator is deleted, which keeps the share.
	if _, err := f.app.DB().Update("users", dbx.Params{"deletedAt": types.NowDateTime().String()}, dbx.HashExp{"id": f.member.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	res := f.as(t, f.admin).Post("/api/shares.list", nil).Expect(t, http.StatusOK)
	list := res.List()
	if !slices.Equal(ids(list), []string{s.Id}) || res.JSON["pagination"].(map[string]any)["total"] != float64(1) {
		t.Fatalf("ids = %v, pagination = %v", ids(list), res.JSON["pagination"])
	}
	if list[0]["lastAccessedAt"] == nil {
		t.Fatal("admins see lastAccessedAt")
	}
	if by, _ := list[0]["createdBy"].(map[string]any); by["id"] != f.member.Id {
		t.Fatalf("createdBy = %v", list[0]["createdBy"])
	}
}

func TestListLeavesOutCollectionsAdminsAreNotIn(t *testing.T) {
	f := setup(t)
	private := f.collection(t, f.member, "Private", "")
	f.share(t, f.member, map[string]any{"documentId": f.doc(t, private, f.member, nil).Id})
	f.share(t, f.member, map[string]any{"outlineCollectionId": private.Id})

	res := f.as(t, f.admin).Post("/api/shares.list", nil).Expect(t, http.StatusOK)
	if len(res.List()) != 0 {
		t.Fatalf("ids = %v", ids(res.List()))
	}
	res = f.as(t, f.member).Post("/api/shares.list", nil).Expect(t, http.StatusOK)
	if len(res.List()) != 2 {
		t.Fatalf("ids = %v", ids(res.List()))
	}
}

func TestListReturnsSharesOfDraftsTheUserCanSee(t *testing.T) {
	f := setup(t)
	filed := f.share(t, f.member, map[string]any{"documentId": f.doc(t, f.open, f.member, map[string]any{"publishedAt": ""}).Id})
	unfiled := f.share(t, f.member, map[string]any{"documentId": f.doc(t, nil, f.member, map[string]any{"publishedAt": ""}).Id})
	other := f.share(t, f.member, map[string]any{"documentId": f.doc(t, nil, f.viewer, map[string]any{"publishedAt": ""}).Id})

	got := ids(f.as(t, f.member).Post("/api/shares.list", nil).Expect(t, http.StatusOK).List())
	slices.Sort(got)
	want := []string{filed.Id, unfiled.Id}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("member ids = %v, want %v", got, want)
	}

	res := f.as(t, f.admin).Post("/api/shares.list", nil).Expect(t, http.StatusOK)
	got = ids(res.List())
	slices.Sort(got)
	want = append(want, other.Id)
	slices.Sort(want)
	if !slices.Equal(got, want) || res.JSON["pagination"].(map[string]any)["total"] != float64(3) {
		t.Fatalf("admin ids = %v, want %v", got, want)
	}
}

func TestListRequiresAuthentication(t *testing.T) {
	f := setup(t)
	f.as(t, nil).Post("/api/shares.list", nil).Expect(t, http.StatusUnauthorized)
}

// --- shares.create ---------------------------------------------------------

func TestCreateValidatesTheTarget(t *testing.T) {
	f := setup(t)
	c := f.as(t, f.member)
	expectMessage(t, c.Post("/api/shares.create", nil).Expect(t, http.StatusBadRequest),
		"body: one of collectionId or documentId is required")
	expectMessage(t, c.Post("/api/shares.create", map[string]any{"documentId": "foo"}).Expect(t, http.StatusBadRequest),
		"documentId: Must be a valid UUID or slug")
	d := f.doc(t, f.open, f.member, nil)
	for _, published := range []bool{false, true} {
		expectMessage(t, c.Post("/api/shares.create", map[string]any{"documentId": d.Id, "collectionId": f.open.Id, "published": published}).Expect(t, http.StatusBadRequest),
			"body: only one of collectionId or documentId may be provided")
	}
}

func TestCreateSharesACollection(t *testing.T) {
	f := setup(t)
	res := f.as(t, f.member).Post("/api/shares.create", map[string]any{"collectionId": f.open.Id}).Expect(t, http.StatusOK)
	data := res.Data()
	if data["published"] != false || data["collectionId"] != f.open.Id || data["sourceTitle"] != "Open" {
		t.Fatalf("data = %v", data)
	}
	if !f.events.Has("shares.create") {
		t.Fatal("shares.create is audited")
	}
}

func TestCreateSharesADocument(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, nil)
	res := f.as(t, f.member).Post("/api/shares.create", map[string]any{"documentId": d.Id}).Expect(t, http.StatusOK)
	data := res.Data()
	if data["published"] != false || data["documentTitle"] != d.GetString("title") || data["includeChildDocuments"] != false {
		t.Fatalf("data = %v", data)
	}
	if data["allowIndexing"] != false || data["allowSubscriptions"] != true || data["expiresAt"] != nil {
		t.Fatalf("defaults = %v", data)
	}
	if url, _ := data["url"].(string); url != "http://outline.test/s/"+data["id"].(string) {
		t.Fatalf("url = %q", url)
	}
	if by, _ := data["createdBy"].(map[string]any); by["id"] != f.member.Id {
		t.Fatalf("createdBy = %v", data["createdBy"])
	}
}

func TestCreatePublishedIncludesChildDocuments(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, nil)
	expiresAt := time.Now().Add(7 * 24 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	res := f.as(t, f.member).Post("/api/shares.create", map[string]any{
		"documentId": d.Id, "published": true, "allowIndexing": true, "showLastUpdated": true, "expiresAt": expiresAt,
	}).Expect(t, http.StatusOK)
	data := res.Data()
	if data["published"] != true || data["includeChildDocuments"] != true || data["allowIndexing"] != true ||
		data["showLastUpdated"] != true || data["expiresAt"] != expiresAt {
		t.Fatalf("data = %v", data)
	}
}

func TestCreatePublishingNeedsShareAccess(t *testing.T) {
	f := setup(t)
	private := f.collection(t, f.admin, "Private", "")
	f.addMember(t, private, f.member, "read")
	d := f.doc(t, private, f.admin, nil)

	f.as(t, f.member).Post("/api/shares.create", map[string]any{"documentId": d.Id, "published": true}).Expect(t, http.StatusForbidden)
	res := f.as(t, f.member).Post("/api/shares.create", map[string]any{"documentId": d.Id}).Expect(t, http.StatusOK)
	f.as(t, f.member).Post("/api/shares.update", map[string]any{"id": res.Data()["id"], "published": true}).Expect(t, http.StatusForbidden)
}

func TestCreateAfterARevokedLink(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, nil)
	revoked := f.share(t, f.member, map[string]any{"documentId": d.Id, "revokedAt": types.NowDateTime()})
	res := f.as(t, f.member).Post("/api/shares.create", map[string]any{"documentId": d.Id}).Expect(t, http.StatusOK)
	if res.Data()["id"] == revoked.Id {
		t.Fatal("a revoked share is not reused")
	}
}

func TestCreateReturnsTheExistingShare(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, nil)
	s := f.share(t, f.member, map[string]any{"documentId": d.Id})
	res := f.as(t, f.member).Post("/api/shares.create", map[string]any{"documentId": d.Id}).Expect(t, http.StatusOK)
	if res.Data()["id"] != s.Id {
		t.Fatalf("id = %v, want %s", res.Data()["id"], s.Id)
	}
}

func TestCreatePublishesAnExistingShareAndKeepsItsCreator(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.admin, nil)
	s := f.share(t, f.admin, map[string]any{"documentId": d.Id, "published": false})
	expiresAt := time.Now().Add(7 * 24 * time.Hour).UTC().Truncate(time.Millisecond)

	res := f.as(t, f.member).Post("/api/shares.create", map[string]any{
		"documentId": d.Id, "published": true, "expiresAt": expiresAt.Format(time.RFC3339Nano),
	}).Expect(t, http.StatusOK)
	data := res.Data()
	if data["id"] != s.Id || data["published"] != true || data["createdBy"].(map[string]any)["id"] != f.admin.Id {
		t.Fatalf("data = %v", data)
	}
	s = f.find(t, "shares", s.Id)
	if !s.GetBool("published") || !s.GetDateTime("expiresAt").Time().Equal(expiresAt) {
		t.Fatalf("share = %v", s)
	}
}

func TestCreateDoesNotDiscloseAPublishedShareToAViewer(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.admin, nil)
	s := f.share(t, f.admin, map[string]any{"documentId": d.Id})
	f.as(t, f.viewer).Post("/api/shares.create", map[string]any{"documentId": d.Id, "published": false}).Expect(t, http.StatusForbidden)
	if !f.find(t, "shares", s.Id).GetBool("published") {
		t.Fatal("the share stays published")
	}
}

func TestCreateWithSharingDisabled(t *testing.T) {
	for _, target := range []string{"team", "collection"} {
		t.Run(target, func(t *testing.T) {
			f := setup(t)
			rec := f.open
			if target == "team" {
				rec = f.team
			}
			rec.Set("sharing", false)
			if err := f.app.Save(rec); err != nil {
				t.Fatal(err)
			}
			d := f.doc(t, f.open, f.member, nil)
			res := f.as(t, f.member).Post("/api/shares.create", map[string]any{"documentId": d.Id}).Expect(t, http.StatusOK)
			f.as(t, f.member).Post("/api/shares.update", map[string]any{"id": res.Data()["id"], "published": true}).Expect(t, http.StatusForbidden)
		})
	}
}

func TestCreateRequiresAuthorization(t *testing.T) {
	f := setup(t)
	f.as(t, nil).Post("/api/shares.create", map[string]any{"documentId": f.doc(t, f.open, f.member, nil).Id}).Expect(t, http.StatusUnauthorized)

	// Another workspace's documents and collections.
	d := f.doc(t, nil, f.stranger, nil)
	for _, published := range []bool{false, true} {
		f.as(t, f.member).Post("/api/shares.create", map[string]any{"documentId": d.Id, "published": published}).Expect(t, http.StatusForbidden)
	}
	f.as(t, f.stranger).Post("/api/shares.create", map[string]any{"collectionId": f.open.Id}).Expect(t, http.StatusForbidden)
}

// --- shares.update ---------------------------------------------------------

func TestUpdateSetsAndClearsExpiresAt(t *testing.T) {
	f := setup(t)
	s := f.share(t, f.admin, map[string]any{"documentId": f.doc(t, f.open, f.admin, nil).Id})
	expiresAt := time.Now().Add(7 * 24 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	c := f.as(t, f.admin)
	if got := c.Post("/api/shares.update", map[string]any{"id": s.Id, "expiresAt": expiresAt}).Expect(t, http.StatusOK).Data()["expiresAt"]; got != expiresAt {
		t.Fatalf("expiresAt = %v", got)
	}
	if got := c.Post("/api/shares.update", map[string]any{"id": s.Id, "expiresAt": nil}).Expect(t, http.StatusOK).Data()["expiresAt"]; got != nil {
		t.Fatalf("expiresAt = %v", got)
	}
	if !f.find(t, "shares", s.Id).GetDateTime("expiresAt").IsZero() {
		t.Fatal("expiresAt is cleared")
	}
}

func TestUpdateValidates(t *testing.T) {
	f := setup(t)
	s := f.share(t, f.member, map[string]any{"documentId": f.doc(t, f.open, f.member, nil).Id})
	c := f.as(t, f.member)
	expectMessage(t, c.Post("/api/shares.update", map[string]any{"id": s.Id, "urlId": "url_id"}).Expect(t, http.StatusBadRequest),
		"urlId: must contain only alphanumeric and dashes")
	c.Post("/api/shares.update", map[string]any{"urlId": "url-id"}).Expect(t, http.StatusBadRequest)
	for _, iconURL := range []string{"not a url", "javascript:alert(1)"} {
		c.Post("/api/shares.update", map[string]any{"id": s.Id, "iconUrl": iconURL}).Expect(t, http.StatusBadRequest)
	}
}

func TestUpdateSetsAndClearsUrlIdTitleAndIconUrl(t *testing.T) {
	f := setup(t)
	s := f.share(t, f.member, map[string]any{"documentId": f.doc(t, f.open, f.member, nil).Id})
	c := f.as(t, f.member)
	data := c.Post("/api/shares.update", map[string]any{
		"id": s.Id, "urlId": "url-id", "title": "Custom Title", "iconUrl": "https://example.com/icon.png",
	}).Expect(t, http.StatusOK).Data()
	if data["urlId"] != "url-id" || data["title"] != "Custom Title" || data["iconUrl"] != "https://example.com/icon.png" {
		t.Fatalf("data = %v", data)
	}
	if data["url"] != "http://outline.test/s/url-id" {
		t.Fatalf("url = %v", data["url"])
	}
	if got := c.Post("/api/shares.update", map[string]any{"id": s.Id, "iconUrl": "/uploads/icon.png"}).Expect(t, http.StatusOK).Data()["iconUrl"]; got != "/uploads/icon.png" {
		t.Fatalf("relative iconUrl = %v", got)
	}
	data = c.Post("/api/shares.update", map[string]any{"id": s.Id, "urlId": nil, "title": "", "iconUrl": nil}).Expect(t, http.StatusOK).Data()
	if data["urlId"] != nil || data["title"] != nil || data["iconUrl"] != nil {
		t.Fatalf("data = %v", data)
	}
}

func TestUpdateRefusesATakenUrlId(t *testing.T) {
	f := setup(t)
	f.share(t, f.member, map[string]any{"documentId": f.doc(t, f.open, f.member, nil).Id, "urlId": "taken"})
	s := f.share(t, f.member, map[string]any{"documentId": f.doc(t, f.open, f.member, nil).Id})
	expectMessage(t, f.as(t, f.member).Post("/api/shares.update", map[string]any{"id": s.Id, "urlId": "taken"}).Expect(t, http.StatusBadRequest),
		"urlId must be unique (urlId)")
}

func TestUpdatePublishes(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, nil)
	s := f.share(t, f.member, map[string]any{"documentId": d.Id, "published": false})
	for _, actor := range []*core.Record{f.member, f.admin} {
		data := f.as(t, actor).Post("/api/shares.update", map[string]any{"id": s.Id, "published": true}).Expect(t, http.StatusOK).Data()
		if data["published"] != true || data["includeChildDocuments"] != true {
			t.Fatalf("%s: data = %v", actor.GetString("email"), data)
		}
	}
	if !f.events.Has("shares.update") {
		t.Fatal("shares.update is audited")
	}
}

func TestUpdateRequiresAuthorization(t *testing.T) {
	f := setup(t)
	s := f.share(t, f.admin, map[string]any{"documentId": f.doc(t, f.open, f.admin, nil).Id})
	f.as(t, nil).Post("/api/shares.update", map[string]any{"id": s.Id, "published": true}).Expect(t, http.StatusUnauthorized)
	f.as(t, f.stranger).Post("/api/shares.update", map[string]any{"id": s.Id, "published": true}).Expect(t, http.StatusForbidden)
	f.as(t, f.viewer).Post("/api/shares.update", map[string]any{"id": s.Id, "published": true}).Expect(t, http.StatusForbidden)
}

// --- shares.revoke ---------------------------------------------------------

func TestRevoke(t *testing.T) {
	f := setup(t)
	c := f.as(t, f.member)
	expectMessage(t, c.Post("/api/shares.revoke", nil).Expect(t, http.StatusBadRequest),
		"id: Required")

	draft := f.share(t, f.member, map[string]any{"documentId": f.doc(t, f.open, f.member, map[string]any{"publishedAt": ""}).Id})
	collection := f.share(t, f.member, map[string]any{"outlineCollectionId": f.open.Id})
	others := f.share(t, f.viewer, map[string]any{"documentId": f.doc(t, f.open, f.member, nil).Id})
	for _, s := range []string{draft.Id, collection.Id} {
		c.Post("/api/shares.revoke", map[string]any{"id": s}).Expect(t, http.StatusOK)
		if f.find(t, "shares", s).GetString("revokedById") != f.member.Id {
			t.Fatalf("share %s is revoked by the member", s)
		}
	}
	if !f.events.Has("shares.revoke") {
		t.Fatal("shares.revoke is audited")
	}

	// Only its creator and admins may revoke a share.
	c.Post("/api/shares.revoke", map[string]any{"id": others.Id}).Expect(t, http.StatusForbidden)
	f.as(t, f.stranger).Post("/api/shares.revoke", map[string]any{"id": others.Id}).Expect(t, http.StatusForbidden)
	f.as(t, nil).Post("/api/shares.revoke", map[string]any{"id": others.Id}).Expect(t, http.StatusUnauthorized)
	f.as(t, f.admin).Post("/api/shares.revoke", map[string]any{"id": others.Id}).Expect(t, http.StatusOK)
}

func TestRevokeOfADeletedDocumentIsNotFound(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, nil)
	s := f.share(t, f.member, map[string]any{"documentId": d.Id})
	d.Set("deletedAt", types.NowDateTime())
	if err := f.app.Save(d); err != nil {
		t.Fatal(err)
	}
	f.as(t, f.member).Post("/api/shares.revoke", map[string]any{"id": s.Id}).Expect(t, http.StatusNotFound)
}
