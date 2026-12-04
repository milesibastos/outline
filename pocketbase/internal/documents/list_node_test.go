package documents_test

// These tests port the #documents.list cases of
// server/routes/api/documents/documents.test.ts, and its out-of-range and
// node-limit cases for documents.search and documents.search_titles. Each
// subtest is named after the Node test it ports and starts from a new
// fixture, as each Node test builds its own team.

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// listIDs returns the ids of a list response.
func listIDs(res testutil.Response) []string {
	var ids []string
	for _, item := range res.List() {
		ids = append(ids, item["id"].(string))
	}
	return ids
}

// list posts body to documents.list as user and expects a 200.
func (f *fixture) list(t *testing.T, user *core.Record, body map[string]any) []string {
	t.Helper()
	return listIDs(f.as(t, user).Post("/api/documents.list", body).Expect(t, http.StatusOK))
}

// listStatus posts body to documents.list as user and expects status.
func (f *fixture) listStatus(t *testing.T, user *core.Record, body map[string]any, status int) testutil.Response {
	t.Helper()
	return f.as(t, user).Post("/api/documents.list", body).Expect(t, status)
}

// memberOf gives user a membership of document d.
func (f *fixture) memberOf(t *testing.T, d, user *core.Record) {
	t.Helper()
	testutil.Save(t, f.app, "user_permissions", map[string]any{
		"documentId": d.Id, "userId": user.Id, "permission": "read", "createdById": d.GetString("createdById"),
	})
}

// touch sets a document's updatedAt, which saving it would reset.
func (f *fixture) touch(t *testing.T, d *core.Record, updatedAt string) {
	t.Helper()
	if _, err := f.app.DB().Update("documents", dbx.Params{"updatedAt": updatedAt}, dbx.HashExp{"id": d.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
}

func expectList(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("listed %v, want %v", got, want)
	}
}

func expectSame(t *testing.T, got []string, want ...string) {
	t.Helper()
	expectList(t, sorted(got), sorted(want)...)
}

func expectMissing(t *testing.T, got []string, id string) {
	t.Helper()
	if slices.Contains(got, id) {
		t.Fatalf("listed %s in %v", id, got)
	}
}

// total is the pagination total of a list response.
func total(res testutil.Response) any { return res.JSON["pagination"].(map[string]any)["total"] }

// refusedOrMissing accepts a refusal with status, or a list without id.
func refusedOrMissing(t *testing.T, res testutil.Response, status int, id string) {
	t.Helper()
	switch res.Code {
	case http.StatusOK:
		expectMissing(t, listIDs(res), id)
	case status:
	default:
		t.Fatalf("unexpected status %d", res.Code)
	}
}

// otherTeam returns an admin of another team and a collection of theirs,
// private unless permission is set.
func (f *fixture) otherTeam(t *testing.T, permission string) (team, admin, c *core.Record) {
	t.Helper()
	team = testutil.Team(t, f.app, "Other")
	admin = testutil.User(t, f.app, team, "b@other.test", "admin")
	return team, admin, f.buildCollection(t, admin, permission, "")
}

// wideOr is an OR of n OR groups of m title leaves.
func wideOr(n, m int) map[string]any {
	groups := make([]map[string]any, n)
	for i := range groups {
		leaves := make([]map[string]any, m)
		for j := range leaves {
			leaves[j] = leaf("title", "eq", "x")
		}
		groups[i] = group("OR", leaves...)
	}
	return group("OR", groups...)
}

func leaf(field, operator string, value any) map[string]any {
	n := map[string]any{"field": field, "operator": operator}
	if value != nil {
		n["value"] = value
	}
	return n
}

func group(operator string, filters ...map[string]any) map[string]any {
	return map[string]any{"operator": operator, "filters": filters}
}

func filters(nodes ...map[string]any) map[string]any {
	return map[string]any{"filters": nodes}
}

// victim is setupVictim: member has no access to the private collection
// closed, which holds the secret document of admin, and has a collection
// of their own.
type victim struct {
	f                 *fixture
	viewer, otherUser *core.Record
	privateCollection *core.Record
	secretDoc         *core.Record
	ownCollection     *core.Record
	ownDoc            *core.Record
}

func setupVictim(t *testing.T) victim {
	f := setup(t)
	v := victim{f: f, viewer: f.member, otherUser: f.admin, privateCollection: f.closed}
	v.secretDoc = f.doc(t, f.closed, f.admin, "TOP SECRET PAYROLL", nil)
	v.ownCollection = f.buildCollection(t, f.member, "read_write", "")
	v.ownDoc = f.doc(t, v.ownCollection, f.member, "Mundane", nil)
	return v
}

// noLeak lists with the filters as the viewer and checks the secret
// document is not among them.
func (v victim) noLeak(t *testing.T, nodes ...map[string]any) []string {
	t.Helper()
	got := v.f.list(t, v.viewer, filters(nodes...))
	expectMissing(t, got, v.secretDoc.Id)
	return got
}

func TestListNode(t *testing.T) {
	// The cases that only read share a fixture.
	shared := setup(t)
	for _, key := range []string{"userId", "collectionId", "parentDocumentId", "backlinkDocumentId"} {
		t.Run("should fail for invalid "+key, func(t *testing.T) {
			f := shared
			res := f.listStatus(t, f.member, map[string]any{key: "invalid"}, http.StatusBadRequest)
			if msg := res.JSON["message"]; msg != key+": Invalid UUID" {
				t.Fatalf("unexpected message %v", msg)
			}
		})
	}

	t.Run("should return documents", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.open, f.member, "Doc", nil)
		expectList(t, f.list(t, f.member, nil), d.Id)
	})

	t.Run("should allow filtering documents with no parent", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.open, f.member, "Doc", nil)
		f.doc(t, f.open, f.member, "child document", map[string]any{"parentDocumentId": d.Id})
		expectList(t, f.list(t, f.member, map[string]any{"parentDocumentId": nil}), d.Id)
	})

	t.Run("should not return draft documents", func(t *testing.T) {
		f := setup(t)
		f.doc(t, f.open, f.member, "Draft", map[string]any{"publishedAt": ""})
		expectList(t, f.list(t, f.member, nil))
	})

	t.Run("should return draft documents when filtering with statusFilter", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.open, f.member, "Draft", map[string]any{"publishedAt": ""})
		res := f.as(t, f.member).Post("/api/documents.list", map[string]any{"statusFilter": []string{"draft"}}).Expect(t, http.StatusOK)
		expectList(t, listIDs(res), d.Id)
		if got := total(res); got != float64(1) {
			t.Fatalf("total %v", got)
		}
	})

	t.Run("should return drafts shared directly with the user", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.open, f.other, "Draft", map[string]any{"publishedAt": ""})
		f.memberOf(t, d, f.member)
		res := f.as(t, f.member).Post("/api/documents.list", map[string]any{"statusFilter": []string{"draft"}}).Expect(t, http.StatusOK)
		expectList(t, listIDs(res), d.Id)
		if got := total(res); got != float64(1) {
			t.Fatalf("total %v", got)
		}
	})

	t.Run("should not return archived documents", func(t *testing.T) {
		f := setup(t)
		f.doc(t, f.open, f.member, "Archived", map[string]any{"archivedAt": types.NowDateTime()})
		expectList(t, f.list(t, f.member, nil))
	})

	t.Run("should return only archived documents in a collection", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.member, "read_write", "")
		archived := f.doc(t, c, f.member, "One", nil)
		f.doc(t, c, f.member, "Two", nil)
		f.doc(t, c, f.member, "Three", nil)
		f.as(t, f.member).Post("/api/documents.archive", map[string]any{"id": archived.Id}).Expect(t, http.StatusOK)
		expectList(t, f.list(t, f.member, map[string]any{"statusFilter": []string{"archived"}, "collectionId": c.Id}), archived.Id)
	})

	t.Run("should return archived documents across all collections user has access to", func(t *testing.T) {
		f := setup(t)
		c1 := f.buildCollection(t, f.member, "read_write", "")
		c2 := f.buildCollection(t, f.member, "read_write", "")
		a := f.doc(t, c1, f.member, "One", nil)
		b := f.doc(t, c2, f.member, "Two", nil)
		c := f.doc(t, c2, f.member, "Three", nil)
		member := f.as(t, f.member)
		member.Post("/api/documents.archive", map[string]any{"id": a.Id}).Expect(t, http.StatusOK)
		member.Post("/api/documents.archive", map[string]any{"id": b.Id}).Expect(t, http.StatusOK)
		got := f.list(t, f.member, map[string]any{"statusFilter": []string{"archived"}})
		expectSame(t, got, a.Id, b.Id)
		expectMissing(t, got, c.Id)
	})

	t.Run("should not return documents in private collections not a member of", func(t *testing.T) {
		f := setup(t)
		f.doc(t, f.closed, f.admin, "Secret", nil)
		expectList(t, f.list(t, f.member, nil))
	})

	t.Run("should allow changing sort direction", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.open, f.member, "Doc", nil)
		another := f.doc(t, f.open, f.member, "another document", nil)
		f.touch(t, d, "2024-01-01 00:00:00.000Z")
		f.touch(t, another, "2024-01-02 00:00:00.000Z")
		expectList(t, f.list(t, f.member, map[string]any{"direction": "ASC"}), d.Id, another.Id)
	})

	t.Run("should allow sorting by collection index", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.member, "read_write", "")
		d := f.doc(t, c, f.member, "Doc", nil)
		another := f.doc(t, c, f.member, "another document", nil)
		f.setStructure(t, c, another, d)
		expectList(t, f.list(t, f.member, map[string]any{"collectionId": c.Id, "sort": "index", "direction": "ASC"}), another.Id, d.Id)
	})

	// structured makes n documents in a new collection of member's, in
	// structure order.
	structured := func(t *testing.T, f *fixture, n int) (*core.Record, []string) {
		c := f.buildCollection(t, f.member, "read_write", "")
		docs := make([]*core.Record, n)
		ids := make([]string, n)
		for i := range docs {
			docs[i] = f.doc(t, c, f.member, fmt.Sprintf("document %d", i), nil)
			ids[i] = docs[i].Id
		}
		f.setStructure(t, c, docs...)
		return c, ids
	}

	t.Run("should allow pagination with collection index sort", func(t *testing.T) {
		f := setup(t)
		c, order := structured(t, f, 25)
		for _, page := range []struct{ offset, size int }{{0, 10}, {10, 10}, {20, 5}} {
			got := f.list(t, f.member, map[string]any{"collectionId": c.Id, "sort": "index", "direction": "ASC", "offset": page.offset, "limit": 10})
			expectList(t, got, order[page.offset:page.offset+page.size]...)
		}
	})

	t.Run("should return total and page from the end with collection index sort", func(t *testing.T) {
		f := setup(t)
		c, order := structured(t, f, 25)
		body := map[string]any{"collectionId": c.Id, "sort": "index", "limit": 10, "direction": "ASC"}
		member := f.as(t, f.member)
		res := member.Post("/api/documents.list", body).Expect(t, http.StatusOK)
		if got := total(res); got != float64(25) {
			t.Fatalf("total %v", got)
		}
		member.Header.Set("x-client-version", "1")
		res = member.Post("/api/documents.list", body).Expect(t, http.StatusOK)
		if len(res.List()) != 10 || total(res) != float64(11) {
			t.Fatalf("client page %d, %v", len(res.List()), res.JSON["pagination"])
		}
		body["direction"] = "DESC"
		want := slices.Clone(order[15:])
		slices.Reverse(want)
		expectList(t, f.list(t, f.member, body), want...)
	})

	t.Run("should allow filtering by collection", func(t *testing.T) {
		f := setup(t)
		f.doc(t, f.open, f.member, "Doc", nil)
		if got := f.list(t, f.member, map[string]any{"collectionId": f.open.Id}); len(got) != 1 {
			t.Fatalf("listed %v", got)
		}
	})

	t.Run("should allow filtering to private collection", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.member, "", "")
		f.doc(t, c, f.member, "Doc", nil)
		if _, err := f.app.DB().Update("user_permissions", dbx.Params{"permission": "read"},
			dbx.HashExp{"outlineCollectionId": c.Id, "userId": f.member.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
		if got := f.list(t, f.member, map[string]any{"collectionId": c.Id}); len(got) != 1 {
			t.Fatalf("listed %v", got)
		}
	})

	backlink := func(t *testing.T, f *fixture, from, to *core.Record) {
		testutil.Save(t, f.app, "relationships", map[string]any{
			"userId": f.member.Id, "documentId": to.Id, "reverseDocumentId": from.Id, "type": "backlink",
		})
	}

	t.Run("should return backlinks", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.open, f.member, "Doc", nil)
		another := f.doc(t, f.open, f.member, "another document", nil)
		backlink(t, f, another, d)
		expectList(t, f.list(t, f.member, map[string]any{"backlinkDocumentId": d.Id}), another.Id)
	})

	t.Run("should filter backlinks by collectionId", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.open, f.member, "Doc", nil)
		c := f.buildCollection(t, f.member, "read_write", "")
		other := f.buildCollection(t, f.member, "read_write", "")
		in := f.doc(t, c, f.member, "In", nil)
		backlink(t, f, in, d)
		backlink(t, f, f.doc(t, other, f.member, "Out", nil), d)
		expectList(t, f.list(t, f.member, map[string]any{"backlinkDocumentId": d.Id, "collectionId": c.Id}), in.Id)
	})

	t.Run("should require authentication", func(t *testing.T) {
		shared.listStatus(t, nil, nil, http.StatusUnauthorized)
	})
}

func TestListFilterDSLNode(t *testing.T) {
	// The cases that refuse a request, or only list, share fixtures.
	shared := setup(t)
	sharedVictim := setupVictim(t)
	const nilUUID = "00000000-0000-0000-0000-000000000000"

	t.Run("should match a simple contains leaf case-insensitively", func(t *testing.T) {
		f := setup(t)
		first := f.doc(t, f.open, f.member, "First document", nil)
		f.doc(t, f.open, f.member, "Second document", nil)
		expectList(t, f.list(t, f.member, filters(leaf("title", "contains", "first"))), first.Id)
	})

	t.Run("should match an OR group", func(t *testing.T) {
		f := setup(t)
		a := f.doc(t, f.open, f.member, "First document", nil)
		b := f.doc(t, f.open, f.member, "Second document", nil)
		got := f.list(t, f.member, filters(group("OR", leaf("title", "eq", "First document"), leaf("title", "eq", "Second document"))))
		expectSame(t, got, a.Id, b.Id)
	})

	t.Run("should match documents created by a user, excluding collaborations", func(t *testing.T) {
		f := setup(t)
		created := f.doc(t, f.open, f.member, "Created", map[string]any{"collaboratorIds": []string{f.member.Id}})
		f.doc(t, f.open, f.other, "Collaborated", map[string]any{"collaboratorIds": []string{f.other.Id, f.member.Id}})
		expectList(t, f.list(t, f.member, filters(leaf("createdById", "eq", f.member.Id))), created.Id)
	})

	for name, body := range map[string]map[string]any{
		"should reject unsupported operators for createdById":                      filters(leaf("createdById", "isNotNull", nil)),
		"should reject an unknown field":                                           filters(leaf("nope", "eq", "x")),
		"should reject a value provided with isNull":                               filters(leaf("publishedAt", "isNull", "x")),
		"should reject a scalar value for the in operator":                         filters(leaf("title", "in", "x")),
		"must reject NOT-style operators that are not in the comparison allowlist": filters(leaf("title", "regexp", ".*")),
		"must reject filters when an empty array is passed":                        {"filters": []any{}},
		"must reject filters when in[] is empty":                                   filters(leaf("title", "in", []string{})),
		"must reject unsupported operators for userId":                             filters(leaf("userId", "isNotNull", nil)),
	} {
		t.Run(name, func(t *testing.T) {
			shared.listStatus(t, shared.member, body, http.StatusBadRequest)
		})
	}

	t.Run("should reject filter nesting beyond the depth limit", func(t *testing.T) {
		f := shared
		nested := leaf("title", "eq", "x")
		for range 6 {
			nested = group("AND", nested)
		}
		f.listStatus(t, f.member, filters(nested), http.StatusBadRequest)
	})

	t.Run("should not leak documents across teams", func(t *testing.T) {
		f := setup(t)
		team, stranger, c := f.otherTeam(t, "read_write")
		f.doc(t, c, stranger, "Cross team", map[string]any{"teamId": team.Id})
		expectList(t, f.list(t, f.member, filters(leaf("title", "eq", "Cross team"))))
	})

	t.Run("should re-run authorize for collectionId in filter", func(t *testing.T) {
		f := setup(t)
		_, _, c := f.otherTeam(t, "")
		f.listStatus(t, f.member, filters(leaf("collectionId", "eq", c.Id)), http.StatusForbidden)
	})

	t.Run("should include archived documents when filter references archivedAt", func(t *testing.T) {
		f := setup(t)
		archived := f.doc(t, f.open, f.member, "Old doc", map[string]any{"archivedAt": types.NowDateTime()})
		if got := f.list(t, f.member, filters(leaf("archivedAt", "isNotNull", nil))); !slices.Contains(got, archived.Id) {
			t.Fatalf("listed %v", got)
		}
	})

	t.Run("should escape LIKE wildcards in contains values", func(t *testing.T) {
		f := setup(t)
		f.doc(t, f.open, f.member, "5050", nil)
		literal := f.doc(t, f.open, f.member, "50% off", nil)
		expectList(t, f.list(t, f.member, filters(leaf("title", "contains", "50%"))), literal.Id)
	})

	t.Run("should produce equivalent results for legacy collectionId and filter", func(t *testing.T) {
		f := setup(t)
		f.doc(t, f.open, f.member, "Doc", nil)
		f.doc(t, f.closed, f.admin, "Elsewhere", nil)
		legacy := f.list(t, f.admin, map[string]any{"collectionId": f.open.Id})
		dsl := f.list(t, f.admin, filters(leaf("collectionId", "eq", f.open.Id)))
		if len(legacy) != 1 {
			t.Fatalf("legacy listed %v", legacy)
		}
		expectSame(t, dsl, legacy...)
	})

	for name, body := range map[string]map[string]any{
		"should reject filters combined with legacy userId":       {"userId": nilUUID, "filters": []any{leaf("title", "eq", "Match")}},
		"should reject filters combined with legacy collectionId": {"collectionId": nilUUID, "filters": []any{leaf("title", "eq", "x")}},
		"should reject filters combined with statusFilter":        {"statusFilter": []string{"archived"}, "filters": []any{leaf("title", "eq", "x")}},
	} {
		t.Run(name, func(t *testing.T) {
			shared.listStatus(t, shared.member, body, http.StatusBadRequest)
		})
	}

	t.Run("should apply parent-doc membership escape for parentDocumentId in filters", func(t *testing.T) {
		f := setup(t)
		parent := f.doc(t, f.closed, f.admin, "Parent", nil)
		child := f.doc(t, f.closed, f.admin, "Child", map[string]any{"parentDocumentId": parent.Id})
		f.memberOf(t, parent, f.member)
		expectList(t, f.list(t, f.member, filters(leaf("parentDocumentId", "eq", parent.Id))), child.Id)
	})

	t.Run("must not leak docs across collections via OR with collectionId+title", func(t *testing.T) {
		v := sharedVictim
		v.noLeak(t, group("OR", leaf("collectionId", "eq", v.ownCollection.Id), leaf("title", "contains", "secret")))
	})

	t.Run("must not leak docs across collections via OR with collectionId+empty contains", func(t *testing.T) {
		v := sharedVictim
		v.noLeak(t, group("OR", leaf("collectionId", "eq", v.ownCollection.Id), leaf("title", "contains", "")))
	})

	t.Run("must not leak docs across collections via OR with collectionId+userId of teammate", func(t *testing.T) {
		v := sharedVictim
		v.noLeak(t, group("OR", leaf("collectionId", "eq", v.ownCollection.Id), leaf("userId", "eq", v.otherUser.Id)))
	})

	t.Run("must not leak docs across collections via OR using collectionId in[]", func(t *testing.T) {
		v := sharedVictim
		v.noLeak(t, group("OR", leaf("collectionId", "in", []string{v.ownCollection.Id}), leaf("title", "contains", "")))
	})

	t.Run("must not leak docs across collections via OR with collectionId nested in AND", func(t *testing.T) {
		v := sharedVictim
		v.noLeak(t, group("OR",
			group("AND", leaf("collectionId", "eq", v.ownCollection.Id), leaf("title", "contains", "x")),
			leaf("title", "contains", "")))
	})

	t.Run("must not leak docs via OR with collectionId+documentId of secret doc", func(t *testing.T) {
		v := sharedVictim
		v.noLeak(t, group("OR", leaf("collectionId", "eq", v.ownCollection.Id), leaf("documentId", "eq", v.secretDoc.Id)))
	})

	t.Run("must not leak docs via deeply nested AND-of-OR with collectionId", func(t *testing.T) {
		v := sharedVictim
		v.noLeak(t, group("AND", group("OR", leaf("collectionId", "eq", v.ownCollection.Id), leaf("title", "contains", ""))))
	})

	t.Run("must not leak docs via top-level array implicit-AND with sibling OR group", func(t *testing.T) {
		v := sharedVictim
		got := v.noLeak(t, leaf("collectionId", "eq", v.ownCollection.Id),
			group("OR", leaf("title", "contains", ""), leaf("title", "contains", "secret")))
		expectList(t, got, v.ownDoc.Id)
	})

	t.Run("must reject OR with one authorized collectionId and one unauthorized collectionId", func(t *testing.T) {
		v := sharedVictim
		v.f.listStatus(t, v.viewer, filters(group("OR",
			leaf("collectionId", "eq", v.ownCollection.Id), leaf("collectionId", "eq", v.privateCollection.Id))), http.StatusForbidden)
	})

	t.Run("must reject in[] containing both an authorized and unauthorized collection", func(t *testing.T) {
		v := sharedVictim
		v.f.listStatus(t, v.viewer, filters(leaf("collectionId", "in", []string{v.ownCollection.Id, v.privateCollection.Id})), http.StatusForbidden)
	})

	t.Run("must not leak docs from a private collection via filtering by teammate userId", func(t *testing.T) {
		v := setupVictim(t)
		testutil.Set(t, v.f.app, v.secretDoc, "collaboratorIds", []string{v.otherUser.Id})
		v.noLeak(t, leaf("userId", "eq", v.otherUser.Id))
	})

	t.Run("must not leak a secret doc by direct documentId lookup", func(t *testing.T) {
		v := sharedVictim
		v.noLeak(t, leaf("documentId", "eq", v.secretDoc.Id))
	})

	t.Run("must not leak secret docs via documentId in[]", func(t *testing.T) {
		v := sharedVictim
		got := v.noLeak(t, leaf("documentId", "in", []string{v.secretDoc.Id, v.ownDoc.Id}))
		expectList(t, got, v.ownDoc.Id)
	})

	t.Run("must not leak archived docs in private collections via archivedAt filter", func(t *testing.T) {
		f := setup(t)
		secret := f.doc(t, f.closed, f.admin, "Archived secret", map[string]any{"archivedAt": types.NowDateTime()})
		expectMissing(t, f.list(t, f.member, filters(leaf("archivedAt", "isNotNull", nil))), secret.Id)
	})

	t.Run("must not bypass collection scope via templateId filter", func(t *testing.T) {
		v := setupVictim(t)
		template := v.f.buildTemplate(t, v.otherUser, v.privateCollection, nil)
		testutil.Set(t, v.f.app, v.secretDoc, "templateId", template.Id)
		v.noLeak(t, leaf("templateId", "eq", template.Id))
	})

	t.Run("must not leak docs across teams via cross-team collectionId in OR", func(t *testing.T) {
		f := setup(t)
		team, stranger, c := f.otherTeam(t, "read_write")
		secret := f.doc(t, c, stranger, "Other team secret", map[string]any{"teamId": team.Id})
		res := f.as(t, f.member).Post("/api/documents.list", filters(group("OR",
			leaf("title", "contains", "secret"), leaf("collectionId", "eq", c.Id))))
		refusedOrMissing(t, res, http.StatusForbidden, secret.Id)
	})

	t.Run("must not leak docs via parentDocumentId membership escape combined with sibling collectionId access", func(t *testing.T) {
		f := setup(t)
		parent := f.doc(t, f.closed, f.admin, "Parent", nil)
		sibling := f.doc(t, f.closed, f.admin, "Sibling not a child", nil)
		f.memberOf(t, parent, f.member)
		got := f.list(t, f.member, filters(leaf("parentDocumentId", "eq", parent.Id), leaf("title", "contains", "")))
		expectMissing(t, got, sibling.Id)
	})

	t.Run("must not leak docs via parentDocumentId in OR with collectionId", func(t *testing.T) {
		f := setup(t)
		parent := f.doc(t, f.closed, f.admin, "Parent", nil)
		f.memberOf(t, parent, f.member)
		child := f.doc(t, f.closed, f.admin, "Child", map[string]any{"parentDocumentId": parent.Id})
		own := f.buildCollection(t, f.member, "read_write", "")
		got := f.list(t, f.member, filters(group("OR", leaf("parentDocumentId", "eq", parent.Id), leaf("collectionId", "eq", own.Id))))
		expectMissing(t, got, child.Id)
	})

	t.Run("must not return drafts of other users via filter", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.member, "read_write", "")
		draft := f.doc(t, c, f.other, "Other user draft", map[string]any{"publishedAt": ""})
		expectMissing(t, f.list(t, f.member, filters(leaf("publishedAt", "isNull", nil))), draft.Id)
	})

	t.Run("should return own drafts via publishedAt isNull filter", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.member, "read_write", "")
		unplaced := f.doc(t, nil, f.member, "My unplaced draft", map[string]any{"publishedAt": ""})
		placed := f.doc(t, c, f.member, "My collection draft", map[string]any{"publishedAt": ""})
		published := f.doc(t, c, f.member, "Published", nil)
		got := f.list(t, f.member, filters(leaf("publishedAt", "isNull", nil)))
		expectSame(t, got, unplaced.Id, placed.Id)
		expectMissing(t, got, published.Id)
	})

	t.Run("should return drafts shared via direct membership when filtering publishedAt", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.member, "read_write", "")
		draft := f.doc(t, c, f.other, "Shared draft", map[string]any{"publishedAt": ""})
		f.memberOf(t, draft, f.member)
		if got := f.list(t, f.member, filters(leaf("publishedAt", "isNull", nil))); !slices.Contains(got, draft.Id) {
			t.Fatalf("listed %v", got)
		}
	})

	for name, node := range map[string]map[string]any{
		"must not bypass collection scope via collectionId neq":       leaf("collectionId", "neq", nilUUID),
		"must not bypass collection scope via collectionId notIn":     leaf("collectionId", "notIn", []string{nilUUID}),
		"must not bypass collection scope via collectionId isNotNull": leaf("collectionId", "isNotNull", nil),
	} {
		t.Run(name, func(t *testing.T) {
			sharedVictim.noLeak(t, node)
		})
	}

	t.Run("must not bypass auth via collectionId pattern matching", func(t *testing.T) {
		v := sharedVictim
		res := v.f.as(t, v.viewer).Post("/api/documents.list", filters(leaf("collectionId", "startsWith", v.privateCollection.Id[:8])))
		refusedOrMissing(t, res, http.StatusBadRequest, v.secretDoc.Id)
	})

	t.Run("must not allow contains-injected SQL wildcards to broaden matches", func(t *testing.T) {
		f := setup(t)
		decoy := f.doc(t, f.open, f.member, "abxc", nil)
		target := f.doc(t, f.open, f.member, "ab_c", nil)
		got := f.list(t, f.member, filters(leaf("title", "contains", "ab_c")))
		expectList(t, got, target.Id)
		expectMissing(t, got, decoy.Id)
	})

	t.Run("must not allow exceeding the top-level filter count limit", func(t *testing.T) {
		f := shared
		nodes := make([]map[string]any, 51)
		for i := range nodes {
			nodes[i] = leaf("title", "eq", "x")
		}
		f.listStatus(t, f.member, filters(nodes...), http.StatusBadRequest)
	})

	t.Run("must not allow exceeding maxInValues limit on in[]", func(t *testing.T) {
		f := shared
		values := make([]string, 101)
		for i := range values {
			values[i] = fmt.Sprintf("00000000-0000-0000-0000-%012d", i)
		}
		f.listStatus(t, f.member, filters(leaf("documentId", "in", values)), http.StatusBadRequest)
	})

	t.Run("must reject SQL-injection attempts in ISO 8601 duration values", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.open, f.member, "Doc", nil)
		res := f.as(t, f.member).Post("/api/documents.list", filters(leaf("updatedAt", "gte", "P1D'; DROP TABLE documents; --")))
		switch res.Code {
		case http.StatusOK:
			expectList(t, listIDs(res))
		case http.StatusBadRequest:
		default:
			t.Fatalf("unexpected status %d", res.Code)
		}
		if _, err := f.app.FindRecordById("documents", d.Id); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("must compare duration-shaped values on non-date fields as strings", func(t *testing.T) {
		f := setup(t)
		zebra := f.doc(t, f.open, f.member, "Zebra", nil)
		if got := f.list(t, f.member, filters(leaf("title", "gte", "P1D"))); !slices.Contains(got, zebra.Id) {
			t.Fatalf("listed %v", got)
		}
	})

	searchEndpoints := []string{"/api/documents.list", "/api/documents.search", "/api/documents.search_titles"}
	const outOfRange = "Date value in request is out of range"

	t.Run("must reject an out-of-range duration rather than fail at the database", func(t *testing.T) {
		f := shared
		member := f.as(t, f.member)
		for _, value := range []string{"-P999999999Y", "P999999999Y", "-PT99999999999999999S"} {
			for _, endpoint := range searchEndpoints {
				res := member.Post(endpoint, map[string]any{"query": "test", "filters": []any{leaf("createdAt", "gte", value)}})
				if res.Code != http.StatusBadRequest || res.JSON["message"] != outOfRange {
					t.Errorf("%s with %s: status %d: %s", endpoint, value, res.Code, res.Body.String())
				}
			}
		}
	})

	t.Run("must reject an out-of-range duration on an unauthenticated share search", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.open, f.admin, "Shared", nil)
		share := f.share(t, d, map[string]any{"includeChildDocuments": true})
		res := f.as(t, nil).Post("/api/documents.search", map[string]any{
			"shareId": share.Id, "query": "test", "filters": []any{leaf("createdAt", "gte", "-P999999999Y")},
		}).Expect(t, http.StatusBadRequest)
		if msg := res.JSON["message"]; msg != outOfRange {
			t.Fatalf("unexpected message %v", msg)
		}
	})

	// Postgres refuses the dates when the query runs, so Node reports every
	// other error first.
	t.Run("reports an out-of-range duration only after authorization and the other checks", func(t *testing.T) {
		f := shared
		member := f.as(t, f.member)
		far := leaf("createdAt", "gte", "-P999999999Y")
		for _, endpoint := range searchEndpoints {
			member.Post(endpoint, map[string]any{
				"query": "test", "filters": []any{leaf("collectionId", "eq", f.closed.Id), far},
			}).Expect(t, http.StatusForbidden)
		}
		for _, endpoint := range []string{"/api/documents.list", "/api/documents.search"} {
			res := member.Post(endpoint, map[string]any{"query": "test", "userId": f.member.Id, "filters": []any{far}}).Expect(t, http.StatusBadRequest)
			if msg, _ := res.JSON["message"].(string); !strings.HasPrefix(msg, "filters cannot be combined") {
				t.Errorf("%s: unexpected message %q", endpoint, msg)
			}
		}
		member.Post("/api/documents.deleted", map[string]any{"sort": "nope", "filters": []any{leaf("deletedAt", "gte", "-P999999999Y")}}).
			ExpectError(t, http.StatusBadRequest, "sort: Invalid input")

		// The schema validates sort before filters, and the query of
		// search_titles before the handler authorizes the filters.
		member.Post("/api/documents.deleted", map[string]any{"sort": "nope", "filters": []any{leaf("nope", "eq", "x")}}).
			ExpectError(t, http.StatusBadRequest, "sort: Invalid input")
		member.Post("/api/documents.search_titles", map[string]any{"query": " ", "filters": []any{leaf("collectionId", "eq", f.closed.Id)}}).
			ExpectError(t, http.StatusBadRequest, "query: Invalid input")
		member.Post("/api/documents.search_titles", map[string]any{"query": " ", "sort": "nope", "filters": []any{leaf("nope", "eq", "x")}}).
			ExpectError(t, http.StatusBadRequest, "query: Invalid input")
		member.Post("/api/documents.search_titles", map[string]any{"query": " ", "limit": 500}).
			ExpectError(t, http.StatusBadRequest, "Pagination limit is too large (max 100)")

		// A query with no term to match still runs, with its filters.
		member.Post("/api/documents.search", map[string]any{"query": "!!!", "filters": []any{far}}).
			ExpectError(t, http.StatusBadRequest, outOfRange)
	})

	t.Run("must reject a filter expression over the node limit", func(t *testing.T) {
		member := shared.as(t, shared.member)
		for _, endpoint := range searchEndpoints {
			member.Post(endpoint, map[string]any{"query": "test", "filters": []any{wideOr(7, 7)}}).Expect(t, http.StatusBadRequest)
		}
	})

	t.Run("must reject a filter list whose entries total over the node limit", func(t *testing.T) {
		wide := wideOr(5, 10)["filters"].([]map[string]any)
		shared.listStatus(t, shared.member, filters(wide...), http.StatusBadRequest)
	})

	t.Run("must accept the widest filter expression the app builds", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.member, "read_write", "")
		f.list(t, f.member, filters(
			leaf("collectionId", "eq", c.Id),
			leaf("userId", "eq", f.member.Id),
			leaf("updatedAt", "gte", "-P1Y"),
			group("OR",
				leaf("archivedAt", "isNotNull", nil),
				group("AND", leaf("archivedAt", "isNull", nil), leaf("publishedAt", "isNotNull", nil)),
				group("AND", leaf("archivedAt", "isNull", nil), leaf("publishedAt", "isNull", nil)),
			),
		))
	})

	t.Run("must not leak draft drafts via OR with createdById self + collectionId of teammate's collection", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.member, "read_write", "")
		draft := f.doc(t, c, f.other, "Other user secret draft", map[string]any{"publishedAt": ""})
		got := f.list(t, f.member, filters(group("OR", leaf("userId", "eq", f.member.Id), leaf("collectionId", "eq", c.Id))))
		expectMissing(t, got, draft.Id)
	})
}

// TestListFilterUppercaseIDs checks that ids sent in upper case match, as Postgres compares
// uuids in any letter case.
func TestListFilterUppercaseIDs(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, "Doc", nil)
	expectList(t, f.list(t, f.member, filters(leaf("documentId", "eq", strings.ToUpper(d.Id)))), d.Id)
}

// TestAuthorizeFilterFieldsNode ports the authorizeFilterFields cases of
// server/models/helpers/Filters.test.ts through documents.list, which runs
// it on its filters.
func TestAuthorizeFilterFieldsNode(t *testing.T) {
	f := setup(t)
	open2 := f.buildCollection(t, f.admin, "read", "")
	for _, c := range []struct {
		name   string
		node   map[string]any
		status int
	}{
		{"is a no-op when the filter does not reference collectionId", leaf("title", "eq", "x"), http.StatusOK},
		{"is a no-op when collectionId only appears via non-eq operators", leaf("collectionId", "isNotNull", nil), http.StatusOK},
		{"authorizes an eq collectionId the user can read", leaf("collectionId", "eq", f.open.Id), http.StatusOK},
		{"authorizes every collection in an in-list", leaf("collectionId", "in", []string{f.open.Id, open2.Id}), http.StatusOK},
		{"authorizes collection references buried inside nested groups",
			group("OR", leaf("title", "eq", "x"), group("AND", leaf("collectionId", "eq", f.open.Id))), http.StatusOK},
		{"throws when the user cannot read the referenced collection", leaf("collectionId", "eq", f.closed.Id), http.StatusForbidden},
		{"throws when any collection in an in-list is unauthorized", leaf("collectionId", "in", []string{open2.Id, f.closed.Id}), http.StatusForbidden},
		{"must authorize EVERY collectionId referenced anywhere in the tree",
			group("OR", leaf("collectionId", "eq", open2.Id), leaf("collectionId", "eq", f.closed.Id)), http.StatusForbidden},
		{"must authorize collectionId inside a deeply nested AND-OR chain",
			group("AND", leaf("title", "contains", "x"), group("OR", group("AND", leaf("collectionId", "eq", f.closed.Id)))), http.StatusForbidden},
		{"must authorize every entry of an in[] list, even with one entry accessible",
			leaf("collectionId", "in", []string{open2.Id, f.closed.Id}), http.StatusForbidden},
	} {
		t.Run(c.name, func(t *testing.T) {
			f.listStatus(t, f.member, filters(c.node), c.status)
		})
	}
}
