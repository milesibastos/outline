package documents_test

// These tests port the documents.search_titles and documents.search tests
// of server/routes/api/documents/documents.test.ts. Each subtest is named
// after the Node test it ports. The shareId searches ("should return
// results using shareId", "should not return drafts using shareId",
// "should not allow search if child documents are not included" and the
// two "combined with shareId" scopes) are ported in share_test.go.

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// resultIDs returns the document ids of a documents.search response.
func resultIDs(t *testing.T, res testutil.Response) []string {
	t.Helper()
	var ids []string
	for _, r := range res.Expect(t, http.StatusOK).List() {
		ids = append(ids, r["document"].(map[string]any)["id"].(string))
	}
	return ids
}

func eq(field string, value any) map[string]any {
	return map[string]any{"field": field, "operator": "eq", "value": value}
}

func group(operator string, filters ...any) map[string]any {
	return map[string]any{"operator": operator, "filters": filters}
}

// victim is setupVictim: a viewer, a teammate's private collection with a
// secret document the viewer cannot read, and a collection of the viewer.
type victim struct {
	viewer, otherUser, privateCollection, secretDoc, ownCollection *core.Record
}

func (f *fixture) setupVictim(t *testing.T, title, text string) victim {
	t.Helper()
	v := victim{viewer: f.buildUser(t, nil, "")}
	v.otherUser = f.buildUser(t, f.teamOf(t, v.viewer), "")
	v.privateCollection = f.buildCollection(t, v.otherUser, "", "")
	v.secretDoc = f.buildDocument(t, v.otherUser, map[string]any{"title": title, "text": text, "collectionId": v.privateCollection.Id})
	v.ownCollection = f.buildCollection(t, v.viewer, "read_write", "")
	return v
}

// sharedWithMember is a document in user's private collection that user
// shares with a new member through documents.add_user, as a draft when
// draft is set.
func (f *fixture) sharedWithMember(t *testing.T, draft bool) (d, member *core.Record) {
	t.Helper()
	user := f.buildUser(t, nil, "")
	c := f.buildCollection(t, user, "", "")
	d = f.buildDocument(t, user, map[string]any{"collectionId": c.Id, "title": "Some title"})
	if draft {
		testutil.Set(t, f.app, d, "publishedAt", "")
	}
	member = f.buildUser(t, f.teamOf(t, user), "")
	f.as(t, user).Post("/api/documents.add_user", map[string]any{"id": d.Id, "userId": member.Id}).Expect(t, http.StatusOK)
	return d, member
}

func TestNodeDocumentsSearchTitles(t *testing.T) {
	f := setup(t)

	titleIDs := func(t *testing.T, user *core.Record, body map[string]any) []string {
		t.Helper()
		return listIDs(f.as(t, user).Post("/api/documents.search_titles", body).Expect(t, http.StatusOK).List())
	}

	t.Run("should include individually shared drafts with a user in search results", func(t *testing.T) {
		d, member := f.sharedWithMember(t, true)
		if got := titleIDs(t, member, map[string]any{"query": "title", "statusFilter": []string{"draft"}}); !slices.Equal(got, []string{d.Id}) {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should include individually shared docs with a user in search results", func(t *testing.T) {
		d, member := f.sharedWithMember(t, false)
		if got := titleIDs(t, member, map[string]any{"query": "title"}); !slices.Equal(got, []string{d.Id}) {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should fail without query", func(t *testing.T) {
		f.as(t, f.buildUser(t, nil, "")).Post("/api/documents.search_titles", nil).
			ExpectError(t, http.StatusBadRequest, "query: Invalid input: expected string, received undefined")
	})

	t.Run("should return case insensitive results for partial query", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, map[string]any{"title": "Super secret"})
		if got := titleIDs(t, user, map[string]any{"query": "SECRET"}); !slices.Equal(got, []string{d.Id}) {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should allow filtering of results by date", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, map[string]any{"title": "Super secret"})
		f.setColumns(t, d, map[string]any{"createdAt": ago(365), "updatedAt": ago(365)})
		if got := titleIDs(t, user, map[string]any{"query": "SECRET", "dateFilter": "day"}); len(got) != 0 {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should allow filtering to include archived", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, map[string]any{"title": "Super secret", "archivedAt": types.NowDateTime()})
		if got := titleIDs(t, user, map[string]any{"query": "SECRET", "statusFilter": []string{"archived"}}); !slices.Equal(got, []string{d.Id}) {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should allow filtering to include drafts", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDraftDocument(t, user, map[string]any{"title": "Super secret"})
		if got := titleIDs(t, user, map[string]any{"query": "SECRET", "statusFilter": []string{"draft"}}); !slices.Equal(got, []string{d.Id}) {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should allow filtering to include a user", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, map[string]any{"title": "Super secret"})
		if got := titleIDs(t, user, map[string]any{"query": "SECRET", "userId": user.Id}); !slices.Equal(got, []string{d.Id}) {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should not include archived or deleted documents", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.buildDocument(t, user, map[string]any{"title": "Super secret", "archivedAt": types.NowDateTime()})
		f.buildDocument(t, user, map[string]any{"title": "Super secret", "deletedAt": types.NowDateTime()})
		if got := titleIDs(t, user, map[string]any{"query": "SECRET", "statusFilter": []string{"published", "draft"}}); len(got) != 0 {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should require authentication", func(t *testing.T) {
		f.as(t, nil).Post("/api/documents.search_titles", nil).Expect(t, http.StatusUnauthorized)
	})

	// filter DSL

	t.Run("should filter by userId via collaboratorIds", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, map[string]any{"title": "match title"})
		f.buildDocument(t, f.buildUser(t, f.teamOf(t, user), ""), map[string]any{"title": "match title"})
		if got := titleIDs(t, user, map[string]any{"query": "match", "filters": []any{eq("userId", user.Id)}}); !slices.Equal(got, []string{d.Id}) {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should filter by documentId scope", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		parent := f.buildDocument(t, user, map[string]any{"title": "parent match"})
		child := f.buildDocument(t, user, map[string]any{"title": "child match", "parentDocumentId": parent.Id, "collectionId": parent.GetString("outlineCollectionId")})
		f.buildDocument(t, user, map[string]any{"title": "unrelated match"})
		if got := sorted(titleIDs(t, user, map[string]any{"query": "match", "filters": []any{eq("documentId", parent.Id)}})); !slices.Equal(got, sorted([]string{parent.Id, child.Id})) {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should reject filters combined with legacy userId", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.as(t, user).Post("/api/documents.search_titles", map[string]any{"query": "match", "userId": user.Id, "filters": []any{eq("userId", user.Id)}}).
			Expect(t, http.StatusBadRequest)
	})

	t.Run("must not leak titles via OR with collectionId+title", func(t *testing.T) {
		v := f.setupVictim(t, "TOP SECRET match", "")
		got := titleIDs(t, v.viewer, map[string]any{"query": "match", "filters": []any{
			group("OR", eq("collectionId", v.ownCollection.Id), map[string]any{"field": "title", "operator": "contains", "value": "match"}),
		}})
		if slices.Contains(got, v.secretDoc.Id) {
			t.Fatalf("leaked %v", got)
		}
	})

	t.Run("must not leak titles via collectionId in[] sibling to a permissive leaf", func(t *testing.T) {
		v := f.setupVictim(t, "TOP SECRET match", "")
		got := titleIDs(t, v.viewer, map[string]any{"query": "match", "filters": []any{
			group("OR", map[string]any{"field": "collectionId", "operator": "in", "value": []string{v.ownCollection.Id}},
				map[string]any{"field": "title", "operator": "contains", "value": ""}),
		}})
		if slices.Contains(got, v.secretDoc.Id) {
			t.Fatalf("leaked %v", got)
		}
	})

	t.Run("must 403 when a private collection is targeted via filter", func(t *testing.T) {
		viewer := f.buildUser(t, nil, "")
		private := f.buildCollection(t, f.buildUser(t, nil, ""), "", "")
		f.as(t, viewer).Post("/api/documents.search_titles", map[string]any{"query": "secret", "filters": []any{eq("collectionId", private.Id)}}).
			Expect(t, http.StatusForbidden)
	})

	t.Run("must 403 on documentId scope to a doc the user cannot read", func(t *testing.T) {
		v := f.setupVictim(t, "Secret parent", "")
		f.as(t, v.viewer).Post("/api/documents.search_titles", map[string]any{"query": "x", "filters": []any{eq("documentId", v.secretDoc.Id)}}).
			Expect(t, http.StatusForbidden)
	})
}

func TestNodeDocumentsSearch(t *testing.T) {
	f := setup(t)

	search := func(t *testing.T, user *core.Record, body map[string]any) []string {
		t.Helper()
		return resultIDs(t, f.as(t, user).Post("/api/documents.search", body))
	}
	expectIDs := func(t *testing.T, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(sorted(got), sorted(want)) {
			t.Fatalf("expected %v, got %v", want, got)
		}
	}
	// teammate is another user of user's workspace, whose documents
	// buildDocument puts in a new collection of theirs that user can read.
	teammate := func(t *testing.T, user *core.Record) *core.Record {
		return f.buildUser(t, f.teamOf(t, user), "")
	}

	t.Run("should return results", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.buildDocument(t, user, map[string]any{"title": "Much test support"})
		data := f.as(t, user).Post("/api/documents.search", map[string]any{"query": "much"}).Expect(t, http.StatusOK).List()
		if len(data) != 1 || data[0]["document"].(map[string]any)["title"] != "Much test support" {
			t.Fatalf("unexpected results %v", data)
		}
	})

	t.Run("should return results in ranked order", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.buildDocument(t, user, map[string]any{"title": "search term", "text": "random text"})
		renamed := f.buildDocument(t, user, map[string]any{"title": "search term", "text": "random text"})
		// Reloaded, as a record keeps its pre-create Original() after a save.
		testutil.Set(t, f.app, f.find(t, "documents", renamed.Id), "title", "change")
		f.buildDocument(t, user, map[string]any{"title": "random text", "text": "search term"})
		data := f.as(t, user).Post("/api/documents.search", map[string]any{"query": "search term"}).Expect(t, http.StatusOK).List()
		if len(data) != 3 {
			t.Fatalf("expected 3 results, got %v", titlesOf(data, "context"))
		}
		for i := 1; i < len(data); i++ {
			if data[i-1]["ranking"].(float64) < data[i]["ranking"].(float64) {
				t.Fatalf("expected descending rankings, got %v", data)
			}
		}
	})

	// search operators

	t.Run("negative search operator", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.buildDocument(t, user, map[string]any{"title": "search term", "text": "random text"})
		first := f.buildDocument(t, user, map[string]any{"title": "title text", "text": "search term"})
		expectIDs(t, search(t, user, map[string]any{"query": "search -random"}), first.Id)
	})

	t.Run("quoted search operator", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.buildDocument(t, user, map[string]any{"title": "document one", "text": "term search"})
		first := f.buildDocument(t, user, map[string]any{"title": "search term", "text": "content"})
		expectIDs(t, search(t, user, map[string]any{"query": `"search term"`}), first.Id)
	})

	t.Run("should not return draft documents", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.buildDocument(t, user, map[string]any{"title": "search term", "text": "search term", "publishedAt": ""})
		expectIDs(t, search(t, user, map[string]any{"query": "search term", "statusFilter": []string{"published", "archived"}}))
	})

	t.Run("should not error when search term is very long", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		expectIDs(t, search(t, user, map[string]any{"query": strings.Repeat("much ", 100) + "longer search term"}))
	})

	t.Run("should return draft documents created by user if chosen", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, map[string]any{"title": "search term", "text": "search term", "publishedAt": ""})
		expectIDs(t, search(t, user, map[string]any{"query": "search term", "statusFilter": []string{"draft"}}), d.Id)
	})

	t.Run("should return drafts without collection too", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDraftDocument(t, user, map[string]any{"title": "some title", "text": "some text"})
		expectIDs(t, search(t, user, map[string]any{"query": "text", "statusFilter": []string{"draft"}}), d.Id)
	})

	t.Run("should not return draft documents created by other users", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.buildDocument(t, teammate(t, user), map[string]any{"title": "search term", "text": "search term", "publishedAt": ""})
		expectIDs(t, search(t, user, map[string]any{"query": "search term", "statusFilter": []string{"draft"}}))
	})

	t.Run("should not return archived documents", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, teammate(t, user), map[string]any{"title": "search term", "text": "search term"})
		f.archive(t, d, user)
		expectIDs(t, search(t, user, map[string]any{"query": "search term", "statusFilter": []string{"published", "draft"}}))
	})

	t.Run("should return archived documents if chosen", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, teammate(t, user), map[string]any{"title": "search term", "text": "search term"})
		f.archive(t, d, user)
		expectIDs(t, search(t, user, map[string]any{"query": "search term", "statusFilter": []string{"archived"}}), d.Id)
	})

	t.Run("should return documents for a specific user", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, map[string]any{"title": "search term", "text": "search term"})
		// This one will be filtered out
		f.buildDocument(t, teammate(t, user), map[string]any{"title": "search term", "text": "search term"})
		expectIDs(t, search(t, user, map[string]any{"query": "search term", "userId": user.Id}), d.Id)
	})

	t.Run("should return documents for a specific private collection", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		owner := teammate(t, user)
		c := f.buildCollection(t, owner, "", "")
		f.collectionMembership(t, c, user, user, "read")
		d := f.buildDocument(t, owner, map[string]any{"title": "search term", "text": "search term", "collectionId": c.Id})
		expectIDs(t, search(t, user, map[string]any{"query": "search term", "collectionId": c.Id}), d.Id)
	})

	t.Run("should return documents for a specific collection", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		other := teammate(t, user)
		d := f.buildDocument(t, other, map[string]any{"title": "search term", "text": "search term"})
		// This one will be filtered out
		f.buildDocument(t, other, map[string]any{"title": "search term", "text": "search term"})
		expectIDs(t, search(t, user, map[string]any{"query": "search term", "collectionId": d.GetString("outlineCollectionId")}), d.Id)
	})

	t.Run("should not return documents in private collections not a member of", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		owner := teammate(t, user)
		c := f.buildCollection(t, owner, "", "")
		f.buildDocument(t, owner, map[string]any{"title": "search term", "text": "search term", "publishedAt": "", "collectionId": c.Id})
		expectIDs(t, search(t, user, map[string]any{"query": "search term"}))
	})

	t.Run("should not allow unknown dateFilter values", func(t *testing.T) {
		f.as(t, f.buildUser(t, nil, "")).Post("/api/documents.search", map[string]any{"query": "search term", "dateFilter": "DROP TABLE students;"}).
			Expect(t, http.StatusBadRequest)
	})

	t.Run("should require authentication", func(t *testing.T) {
		f.as(t, nil).Post("/api/documents.search", map[string]any{"query": "search term"}).
			ExpectError(t, http.StatusUnauthorized, "Authentication error")
	})

	t.Run("should save search term, hits and source", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.as(t, user).Post("/api/documents.search", map[string]any{"query": "my term"}).Expect(t, http.StatusOK)
		queries, err := f.app.FindAllRecords("search_queries", dbx.HashExp{"teamId": user.GetString("teamId"), "query": "my term"})
		if err != nil {
			t.Fatal(err)
		}
		if len(queries) != 1 || queries[0].GetInt("results") != 0 || queries[0].GetString("source") != "app" ||
			queries[0].GetFloat("duration") != float64(queries[0].GetInt("duration")) || queries[0].GetInt("duration") < 0 {
			t.Fatalf("unexpected search queries %v", queries)
		}
	})

	t.Run("should include individually shared docs with a user in search results", func(t *testing.T) {
		d, member := f.sharedWithMember(t, false)
		expectIDs(t, search(t, member, map[string]any{"query": "title"}), d.Id)
	})

	t.Run("should include individually shared drafts with a user in search results", func(t *testing.T) {
		d, member := f.sharedWithMember(t, true)
		expectIDs(t, search(t, member, map[string]any{"query": "title", "statusFilter": []string{"draft"}}), d.Id)
	})

	t.Run("should not return documents from other collections when filtering by specific collection without search term", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c1 := f.buildCollection(t, user, "read_write", "")
		c2 := f.buildCollection(t, user, "read_write", "")
		var want []string
		for _, title := range []string{"document 1 in collection 1", "document 2 in collection 1"} {
			want = append(want, f.buildDocument(t, user, map[string]any{"collectionId": c1.Id, "title": title}).Id)
		}
		for _, title := range []string{"document 1 in collection 2", "document 2 in collection 2"} {
			f.buildDocument(t, user, map[string]any{"collectionId": c2.Id, "title": title})
		}
		expectIDs(t, search(t, user, map[string]any{"collectionId": c1.Id}), want...)
	})

	// filter DSL

	t.Run("should produce equivalent results for legacy collectionId and filter", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, map[string]any{"title": "search term", "text": "search term"})
		c := d.GetString("outlineCollectionId")
		legacy := search(t, user, map[string]any{"query": "search term", "collectionId": c})
		filtered := search(t, user, map[string]any{"query": "search term", "filters": []any{eq("collectionId", c)}})
		expectIDs(t, filtered, legacy...)
	})

	t.Run("should filter by userId via collaboratorIds", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, map[string]any{"title": "search term", "text": "search term"})
		f.buildDocument(t, teammate(t, user), map[string]any{"title": "search term", "text": "search term"})
		expectIDs(t, search(t, user, map[string]any{"query": "search term", "filters": []any{eq("userId", user.Id)}}), d.Id)
	})

	// tree is a parent with a child and an unrelated document, all matching
	// "search term".
	tree := func(t *testing.T, user *core.Record, parentTitle string) (parent, child *core.Record) {
		parent = f.buildDocument(t, user, map[string]any{"title": parentTitle, "text": "search term"})
		child = f.buildDocument(t, user, map[string]any{"title": "child" + strings.TrimPrefix(parentTitle, "parent"), "text": "search term",
			"parentDocumentId": parent.Id, "collectionId": parent.GetString("outlineCollectionId")})
		return parent, child
	}

	t.Run("should filter by documentId scope", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		parent, child := tree(t, user, "parent")
		f.buildDocument(t, user, map[string]any{"title": "unrelated", "text": "search term"})
		expectIDs(t, search(t, user, map[string]any{"query": "search term", "filters": []any{eq("documentId", parent.Id)}}), parent.Id, child.Id)
	})

	t.Run("should filter by documentId in[] scope", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		parentA, childA := tree(t, user, "parentA")
		parentB := f.buildDocument(t, user, map[string]any{"title": "parentB", "text": "search term"})
		f.buildDocument(t, user, map[string]any{"title": "unrelated", "text": "search term"})
		expectIDs(t, search(t, user, map[string]any{"query": "search term", "filters": []any{
			map[string]any{"field": "documentId", "operator": "in", "value": []string{parentA.Id, parentB.Id}},
		}}), parentA.Id, childA.Id, parentB.Id)
	})

	t.Run("should expand documentId leaves nested inside groups", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		parentA := f.buildDocument(t, user, map[string]any{"title": "parentA", "text": "search term"})
		parentB := f.buildDocument(t, user, map[string]any{"title": "parentB", "text": "search term"})
		f.buildDocument(t, user, map[string]any{"title": "unrelated", "text": "search term"})
		expectIDs(t, search(t, user, map[string]any{"query": "search term", "filters": []any{
			group("OR", eq("documentId", parentA.Id), eq("documentId", parentB.Id)),
		}}), parentA.Id, parentB.Id)
	})

	t.Run("should reject unsupported operators for documentId", func(t *testing.T) {
		f.as(t, f.buildUser(t, nil, "")).Post("/api/documents.search", map[string]any{"query": "search term",
			"filters": []any{map[string]any{"field": "documentId", "operator": "isNotNull"}}}).Expect(t, http.StatusBadRequest)
	})

	t.Run("should reject unsupported operators for userId", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.as(t, user).Post("/api/documents.search", map[string]any{"query": "search term",
			"filters": []any{map[string]any{"field": "userId", "operator": "neq", "value": user.Id}}}).Expect(t, http.StatusBadRequest)
	})

	t.Run("should re-run authorize for collectionId in filter", func(t *testing.T) {
		private := f.buildCollection(t, f.buildUser(t, nil, ""), "", "")
		f.as(t, f.buildUser(t, nil, "")).Post("/api/documents.search", map[string]any{"query": "search term",
			"filters": []any{eq("collectionId", private.Id)}}).Expect(t, http.StatusForbidden)
	})

	t.Run("should reject filters combined with legacy collectionId", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c := f.buildDocument(t, user, nil).GetString("outlineCollectionId")
		f.as(t, user).Post("/api/documents.search", map[string]any{"collectionId": c, "filters": []any{eq("collectionId", c)}}).
			Expect(t, http.StatusBadRequest)
	})

	t.Run("supports title contains as an additional filter alongside the FTS query", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		match := f.buildDocument(t, user, map[string]any{"title": "match needle", "text": "search term"})
		f.buildDocument(t, user, map[string]any{"title": "no needle here", "text": "search term"})
		got := search(t, user, map[string]any{"query": "search term", "filters": []any{map[string]any{"field": "title", "operator": "contains", "value": "match"}}})
		if !slices.Contains(got, match.Id) {
			t.Fatalf("expected %s in %v", match.Id, got)
		}
	})

	t.Run("supports an OR group at top level without bypassing visibility", func(t *testing.T) {
		v := f.setupVictim(t, "unused", "")
		own := f.buildDocument(t, v.viewer, map[string]any{"title": "search term in own", "text": "search term", "collectionId": v.ownCollection.Id})
		got := search(t, v.viewer, map[string]any{"query": "search term", "filters": []any{
			group("OR", eq("collectionId", v.ownCollection.Id), eq("userId", v.otherUser.Id)),
		}})
		if !slices.Contains(got, own.Id) {
			t.Fatalf("expected %s in %v", own.Id, got)
		}
	})

	for _, tc := range []struct {
		name   string
		filter func(v victim) map[string]any
	}{
		{"must not leak docs across collections via OR with collectionId+title", func(v victim) map[string]any {
			return group("OR", eq("collectionId", v.ownCollection.Id), map[string]any{"field": "title", "operator": "contains", "value": "secret"})
		}},
		{"must not leak docs via OR with collectionId+userId of teammate", func(v victim) map[string]any {
			return group("OR", eq("collectionId", v.ownCollection.Id), eq("userId", v.otherUser.Id))
		}},
		{"must not leak docs via deeply nested AND-of-OR with collectionId", func(v victim) map[string]any {
			return group("AND", group("OR", eq("collectionId", v.ownCollection.Id), map[string]any{"field": "title", "operator": "contains", "value": ""}))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := f.setupVictim(t, "TOP SECRET PAYROLL", "secret material body")
			if got := search(t, v.viewer, map[string]any{"query": "secret material", "filters": []any{tc.filter(v)}}); slices.Contains(got, v.secretDoc.Id) {
				t.Fatalf("leaked %v", got)
			}
		})
	}

	t.Run("must 403 when filter targets a private collection", func(t *testing.T) {
		private := f.buildCollection(t, f.buildUser(t, nil, ""), "", "")
		f.as(t, f.buildUser(t, nil, "")).Post("/api/documents.search", map[string]any{"query": "x",
			"filters": []any{eq("collectionId", private.Id)}}).Expect(t, http.StatusForbidden)
	})

	t.Run("must 403 when filter targets a documentId in a private collection", func(t *testing.T) {
		v := f.setupVictim(t, "Secret", "")
		f.as(t, v.viewer).Post("/api/documents.search", map[string]any{"query": "x",
			"filters": []any{eq("documentId", v.secretDoc.Id)}}).Expect(t, http.StatusForbidden)
	})

	t.Run("must 403 when in[] contains both an authorized and unauthorized collection", func(t *testing.T) {
		v := f.setupVictim(t, "TOP SECRET PAYROLL", "secret material body")
		f.as(t, v.viewer).Post("/api/documents.search", map[string]any{"query": "x", "filters": []any{
			map[string]any{"field": "collectionId", "operator": "in", "value": []string{v.ownCollection.Id, v.privateCollection.Id}},
		}}).Expect(t, http.StatusForbidden)
	})
}
