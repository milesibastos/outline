package documents_test

// These tests port plugins/search-postgres/server/PostgresSearchProvider.test.ts.
// Each Node case builds a team of its own, and so does each case here.
//
// searchForUser is documents.search and searchTitlesForUser is
// documents.search_titles, called as the user. searchForTeam only searches
// a public share in Go, so its cases search a share of the collection, or
// of the document they share. "should not return results from private
// collections without providing collectionId" and "should handle no
// collections" have no share to search and are left out.
// searchCollectionsForUser is ported in internal/suggestions, and
// webSearchQuery in search_internal_test.go.

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// searchTeam is a workspace of its own with two members, user and other.
type searchTeam struct {
	f                 *fixture
	team, user, other *core.Record
}

var searchTeams = 0

func (f *fixture) searchTeam(t *testing.T) *searchTeam {
	t.Helper()
	searchTeams++
	team := testutil.Team(t, f.app, "Team")
	return &searchTeam{
		f: f, team: team,
		user:  testutil.User(t, f.app, team, fmt.Sprintf("user%d@search.test", searchTeams), "member"),
		other: testutil.User(t, f.app, team, fmt.Sprintf("other%d@search.test", searchTeams), "member"),
	}
}

// collection is buildCollection by creator: members can edit it, unless
// private.
func (s *searchTeam) collection(t *testing.T, creator *core.Record, private bool) *core.Record {
	t.Helper()
	permission := "read_write"
	if private {
		permission = ""
	}
	return s.f.buildCollection(t, creator, permission, "")
}

// doc is buildDocument in the team: published by user in c, with extra
// columns.
func (s *searchTeam) doc(t *testing.T, c, user *core.Record, title string, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{"teamId": s.team.Id}
	for k, v := range extra {
		data[k] = v
	}
	return s.f.doc(t, c, user, title, data)
}

var (
	draft    = map[string]any{"publishedAt": ""}
	archived = map[string]any{"archivedAt": types.NowDateTime()}
)

// statuses builds the user's own documents of the status cases: a draft
// and a published and an archived document in a collection of theirs,
// with a draft in another team that must never be found.
func (s *searchTeam) statuses(t *testing.T, titles ...string) {
	t.Helper()
	elsewhere := s.f.searchTeam(t)
	elsewhere.doc(t, elsewhere.collection(t, elsewhere.user, false), elsewhere.user, "test", draft)
	c := s.collection(t, s.user, false)
	s.doc(t, c, s.user, titles[0], draft)
	s.doc(t, c, s.user, titles[1], nil)
	s.doc(t, c, s.user, titles[2], archived)
}

// retitle is document.title = title; document.save().
func (s *searchTeam) retitle(t *testing.T, d *core.Record, title string) {
	t.Helper()
	d = s.f.find(t, "documents", d.Id)
	d.Set("title", title)
	if err := s.f.app.Save(d); err != nil {
		t.Fatal(err)
	}
}

// setDates writes timestamps PocketBase sets itself on save.
func (s *searchTeam) setDates(t *testing.T, d *core.Record, dates map[string]string) {
	t.Helper()
	params := dbx.Params{}
	for k, v := range dates {
		params[k] = v + " 00:00:00.000Z"
	}
	if _, err := s.f.app.DB().Update("documents", params, dbx.HashExp{"id": d.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
}

// group is buildGroup with the user added, and a membership of the group
// on d.
func (s *searchTeam) groupMembership(t *testing.T, d *core.Record, permission string) {
	t.Helper()
	g := testutil.Save(t, s.f.app, "groups", map[string]any{"name": "Group", "teamId": s.team.Id, "createdById": s.other.Id})
	testutil.Save(t, s.f.app, "group_users", map[string]any{"groupId": g.Id, "userId": s.user.Id, "createdById": s.other.Id})
	testutil.Save(t, s.f.app, "group_permissions", map[string]any{
		"groupId": g.Id, "documentId": d.Id, "createdById": s.other.Id, "permission": permission,
	})
}

// share publishes a share of the collection or document with its children.
func (s *searchTeam) share(t *testing.T, field, id string) *core.Record {
	t.Helper()
	return testutil.Save(t, s.f.app, "shares", map[string]any{
		"teamId": s.team.Id, "userId": s.user.Id, field: id, "published": true, "includeChildDocuments": true,
	})
}

// searchResults is the search's results and total.
type searchResults struct {
	ids      []string
	rankings []float64
	contexts []string
	total    int
}

func readResults(res testutil.Response) searchResults {
	var out searchResults
	for _, item := range res.List() {
		out.ids = append(out.ids, item["document"].(map[string]any)["id"].(string))
		ranking, _ := item["ranking"].(float64)
		out.rankings = append(out.rankings, ranking)
		context, _ := item["context"].(string)
		out.contexts = append(out.contexts, context)
	}
	out.total = int(res.JSON["pagination"].(map[string]any)["total"].(float64))
	return out
}

// searchForUser is documents.search as the user.
func (s *searchTeam) searchForUser(t *testing.T, body map[string]any) searchResults {
	t.Helper()
	return readResults(s.f.as(t, s.user).Post("/api/documents.search", body).Expect(t, http.StatusOK))
}

// searchForTeam is documents.search of the share, without a session.
func (s *searchTeam) searchForTeam(t *testing.T, share *core.Record, body map[string]any) searchResults {
	t.Helper()
	body["shareId"] = share.Id
	return readResults(testutil.Anonymous(t, s.f.handler).Post("/api/documents.search", body).Expect(t, http.StatusOK))
}

// searchTitlesForUser is documents.search_titles as the user: the ids found.
func (s *searchTeam) searchTitlesForUser(t *testing.T, body map[string]any) []string {
	t.Helper()
	var ids []string
	for _, d := range s.f.as(t, s.user).Post("/api/documents.search_titles", body).Expect(t, http.StatusOK).List() {
		ids = append(ids, d["id"].(string))
	}
	return ids
}

// The filters of the status cases.
func condition(field, operator string) map[string]any {
	return map[string]any{"field": field, "operator": operator}
}

func group(operator string, filters ...map[string]any) map[string]any {
	return map[string]any{"operator": operator, "filters": filters}
}

var (
	draftsFilter    = group("AND", condition("archivedAt", "isNull"), condition("publishedAt", "isNull"))
	publishedFilter = group("AND", condition("archivedAt", "isNull"), condition("publishedAt", "isNotNull"))
	archivedFilter  = condition("archivedAt", "isNotNull")
)

func withFilter(body map[string]any, node map[string]any) map[string]any {
	body["filters"] = []any{node}
	return body
}

func collectionFilter(c *core.Record) map[string]any {
	return map[string]any{"field": "collectionId", "operator": "eq", "value": c.Id}
}

func expectResultIDs(t *testing.T, got []string, want ...*core.Record) {
	t.Helper()
	ids := make([]string, len(want))
	for i, d := range want {
		ids[i] = d.Id
	}
	if !slices.Equal(got, ids) {
		t.Fatalf("results = %v, want %v", got, ids)
	}
}

func TestNodeSearchForTeam(t *testing.T) {
	f := setup(t)

	t.Run("should return search results from public collections", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		d := s.doc(t, c, s.user, "test", nil)
		expectResultIDs(t, s.searchForTeam(t, s.share(t, "outlineCollectionId", c.Id), map[string]any{"query": "test"}).ids, d)
	})

	t.Run("should return search results from a collection without search term", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		d1 := s.doc(t, c, s.user, "document 1", nil)
		d2 := s.doc(t, c, s.user, "document 2", nil)
		got := s.searchForTeam(t, s.share(t, "outlineCollectionId", c.Id), map[string]any{}).ids
		if !slices.Equal(sorted(got), sorted([]string{d1.Id, d2.Id})) {
			t.Fatalf("results = %v", got)
		}
	})

	t.Run("should return results from private collections when collectionId is provided", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, true)
		d := s.doc(t, c, s.user, "test", nil)
		share := s.share(t, "outlineCollectionId", c.Id)
		expectResultIDs(t, s.searchForTeam(t, share, withFilter(map[string]any{"query": "test"}, collectionFilter(c))).ids, d)
	})

	t.Run("should return results from document tree of shared document", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, true)
		d := s.doc(t, c, s.user, "test 1", nil)
		s.doc(t, c, s.user, "test 2", nil)
		share := s.share(t, "documentId", d.Id)
		expectResultIDs(t, s.searchForTeam(t, share, withFilter(map[string]any{"query": "test"}, collectionFilter(c))).ids, d)
	})

	t.Run("should handle backslashes in search term", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		d := s.doc(t, c, s.user, `test with backslash \`, nil)
		expectResultIDs(t, s.searchForTeam(t, s.share(t, "outlineCollectionId", c.Id), map[string]any{"query": `test with backslash \`}).ids, d)
	})

	t.Run("should return the total count of search results", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		s.doc(t, c, s.user, "test number 1", nil)
		s.doc(t, c, s.user, "test number 2", nil)
		if got := s.searchForTeam(t, s.share(t, "outlineCollectionId", c.Id), map[string]any{"query": "test"}).total; got != 2 {
			t.Fatalf("total = %d", got)
		}
	})

	t.Run("should return the document when searched with their previous titles", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		s.retitle(t, s.doc(t, c, s.user, "test number 1", nil), "change")
		if got := s.searchForTeam(t, s.share(t, "outlineCollectionId", c.Id), map[string]any{"query": "test number"}).total; got != 1 {
			t.Fatalf("total = %d", got)
		}
	})

	t.Run("should not return the document when searched with neither the titles nor the previous titles", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		s.retitle(t, s.doc(t, c, s.user, "test number 1", nil), "change")
		if got := s.searchForTeam(t, s.share(t, "outlineCollectionId", c.Id), map[string]any{"query": "title doesn't exist"}).total; got != 0 {
			t.Fatalf("total = %d", got)
		}
	})

	t.Run("should retry as a quoted query when there are no results", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		d := s.doc(t, c, s.user, "Platform", map[string]any{"text": "Container orchestration at scale"})
		expectResultIDs(t, s.searchForTeam(t, s.share(t, "outlineCollectionId", c.Id), map[string]any{"query": "chestration"}).ids, d)
	})
}

func TestNodeSearchForUser(t *testing.T) {
	f := setup(t)

	t.Run("should return search results from collections", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		d := s.doc(t, c, s.user, "test", nil)
		s.doc(t, c, s.user, "test", map[string]any{"deletedAt": types.NowDateTime()})
		got := s.searchForUser(t, map[string]any{"query": "test"})
		expectResultIDs(t, got.ids, d)
		if got.rankings[0] <= 0 {
			t.Fatalf("ranking = %v", got.rankings[0])
		}
	})

	t.Run("should return search results for a user without search term", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		d1 := s.doc(t, c, s.user, "document 1", nil)
		d2 := s.doc(t, c, s.user, "document 2", nil)
		if got := s.searchForUser(t, map[string]any{}).ids; !slices.Equal(sorted(got), sorted([]string{d1.Id, d2.Id})) {
			t.Fatalf("results = %v", got)
		}
	})

	t.Run("should return search results from a collection without search term", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		d1 := s.doc(t, c, s.user, "document 1", nil)
		d2 := s.doc(t, c, s.user, "document 2", nil)
		if got := s.searchForUser(t, withFilter(map[string]any{}, collectionFilter(c))).ids; !slices.Equal(sorted(got), sorted([]string{d1.Id, d2.Id})) {
			t.Fatalf("results = %v", got)
		}
	})

	t.Run("should not return documents from other collections when filtering by specific collection without search term", func(t *testing.T) {
		s := f.searchTeam(t)
		c1 := s.collection(t, s.user, false)
		c2 := s.collection(t, s.user, false)
		d1 := s.doc(t, c1, s.user, "document 1 in collection 1", nil)
		d2 := s.doc(t, c1, s.user, "document 2 in collection 1", nil)
		s.doc(t, c2, s.user, "document 1 in collection 2", nil)
		s.doc(t, c2, s.user, "document 2 in collection 2", nil)
		if got := s.searchForUser(t, withFilter(map[string]any{}, collectionFilter(c1))).ids; !slices.Equal(sorted(got), sorted([]string{d1.Id, d2.Id})) {
			t.Fatalf("results = %v", got)
		}
	})

	t.Run("should handle no collections", func(t *testing.T) {
		s := f.searchTeam(t)
		if got := s.searchForUser(t, map[string]any{"query": "test"}).ids; len(got) != 0 {
			t.Fatalf("results = %v", got)
		}
	})

	t.Run("should search only drafts created by user", func(t *testing.T) {
		s := f.searchTeam(t)
		s.statuses(t, "test", "test", "test")
		if got := s.searchForUser(t, withFilter(map[string]any{"query": "test"}, draftsFilter)).ids; len(got) != 1 {
			t.Fatalf("results = %v", got)
		}
	})

	t.Run("should include drafts with no collection created by user", func(t *testing.T) {
		s := f.searchTeam(t)
		d := s.doc(t, nil, s.user, "test", draft)
		expectResultIDs(t, s.searchForUser(t, withFilter(map[string]any{"query": "test"}, draftsFilter)).ids, d)
	})

	t.Run("should not include drafts created by user in inaccessible collections", func(t *testing.T) {
		s := f.searchTeam(t)
		private := s.collection(t, s.other, true)
		s.doc(t, private, s.user, "test", draft)
		if got := s.searchForUser(t, withFilter(map[string]any{"query": "test"}, draftsFilter)).ids; len(got) != 0 {
			t.Fatalf("results = %v", got)
		}
	})

	t.Run("should not include drafts with user read permission", func(t *testing.T) {
		s := f.searchTeam(t)
		elsewhere := f.searchTeam(t)
		elsewhere.doc(t, elsewhere.collection(t, elsewhere.user, false), elsewhere.user, "test", draft)
		d := s.doc(t, s.collection(t, s.user, false), s.user, "test", draft)
		testutil.Save(t, f.app, "user_permissions", map[string]any{
			"createdById": s.user.Id, "documentId": d.Id, "userId": s.user.Id, "permission": "read",
		})
		filter := group("OR", publishedFilter, archivedFilter)
		if got := s.searchForUser(t, withFilter(map[string]any{"query": "test"}, filter)).ids; len(got) != 0 {
			t.Fatalf("results = %v", got)
		}
	})

	t.Run("should search only published created by user", func(t *testing.T) {
		s := f.searchTeam(t)
		s.statuses(t, "test", "test", "test")
		if got := s.searchForUser(t, withFilter(map[string]any{"query": "test"}, publishedFilter)).ids; len(got) != 1 {
			t.Fatalf("results = %v", got)
		}
	})

	t.Run("should search only archived documents created by user", func(t *testing.T) {
		s := f.searchTeam(t)
		s.statuses(t, "test", "test", "test")
		if got := s.searchForUser(t, withFilter(map[string]any{"query": "test"}, archivedFilter)).ids; len(got) != 1 {
			t.Fatalf("results = %v", got)
		}
	})

	t.Run("should return results from archived and published", func(t *testing.T) {
		s := f.searchTeam(t)
		s.statuses(t, "test", "test", "test")
		filter := group("OR", archivedFilter, publishedFilter)
		if got := s.searchForUser(t, withFilter(map[string]any{"query": "test"}, filter)).ids; len(got) != 2 {
			t.Fatalf("results = %v", got)
		}
	})

	t.Run("should return results from drafts and published", func(t *testing.T) {
		s := f.searchTeam(t)
		s.statuses(t, "draft", "not draft", "archived not draft")
		filter := group("OR", publishedFilter, draftsFilter)
		if got := s.searchForUser(t, withFilter(map[string]any{"query": "draft"}, filter)).ids; len(got) != 2 {
			t.Fatalf("results = %v", got)
		}
	})

	t.Run("should include results from drafts and archived", func(t *testing.T) {
		s := f.searchTeam(t)
		s.statuses(t, "draft", "not draft", "archived not draft")
		filter := group("OR", draftsFilter, archivedFilter)
		if got := s.searchForUser(t, withFilter(map[string]any{"query": "draft"}, filter)).ids; len(got) != 2 {
			t.Fatalf("results = %v", got)
		}
	})

	t.Run("should return the total count of search results", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		s.doc(t, c, s.user, "test number 1", nil)
		s.doc(t, c, s.user, "test number 2", nil)
		if got := s.searchForUser(t, map[string]any{"query": "test"}).total; got != 2 {
			t.Fatalf("total = %d", got)
		}
	})

	t.Run("should return the document when searched with their previous titles", func(t *testing.T) {
		s := f.searchTeam(t)
		s.retitle(t, s.doc(t, s.collection(t, s.user, false), s.user, "test number 1", nil), "change")
		if got := s.searchForUser(t, map[string]any{"query": "test number"}).total; got != 1 {
			t.Fatalf("total = %d", got)
		}
	})

	t.Run("should not return the document when searched with neither the titles nor the previous titles", func(t *testing.T) {
		s := f.searchTeam(t)
		s.retitle(t, s.doc(t, s.collection(t, s.user, false), s.user, "test number 1", nil), "change")
		if got := s.searchForUser(t, map[string]any{"query": "title doesn't exist"}).total; got != 0 {
			t.Fatalf("total = %d", got)
		}
	})

	t.Run("should find exact phrases", func(t *testing.T) {
		s := f.searchTeam(t)
		d := s.doc(t, s.collection(t, s.user, false), s.user, "", map[string]any{"text": "test number 1"})
		s.retitle(t, d, "change")
		if got := s.searchForUser(t, map[string]any{"query": `"test number"`}).total; got != 1 {
			t.Fatalf("total = %d", got)
		}
	})

	t.Run("should find identifiers inside dot separated identifiers", func(t *testing.T) {
		s := f.searchTeam(t)
		d := s.doc(t, s.collection(t, s.user, false), s.user, "Registers", map[string]any{"text": "When dsws_config.2.ws_fp4tofp8_cvt == 1"})
		for _, query := range []string{
			"ws_fp4tofp8_cvt", "WS_FP4TOFP8_CVT", "config.2.ws_fp4tofp8_cvt", "registers ws_fp4tofp8_cvt", "the ws_fp4tofp8_cvt",
		} {
			expectResultIDs(t, s.searchForUser(t, map[string]any{"query": query}).ids, d)
		}
		for _, query := range []string{"missing ws_fp4tofp8_cvt", "ws_fp4tofp8_cvt_x"} {
			if got := s.searchForUser(t, map[string]any{"query": query}).total; got != 0 {
				t.Fatalf("%q: total = %d", query, got)
			}
		}
	})

	t.Run("should match underscores in identifiers literally", func(t *testing.T) {
		s := f.searchTeam(t)
		s.doc(t, s.collection(t, s.user, false), s.user, "", map[string]any{"text": "When dsws_config.2.wsXcvt == 1"})
		if got := s.searchForUser(t, map[string]any{"query": "ws_cvt"}).total; got != 0 {
			t.Fatalf("total = %d", got)
		}
	})

	t.Run("should handle a query that starts with a quote after an identifier", func(t *testing.T) {
		s := f.searchTeam(t)
		s.doc(t, s.collection(t, s.user, false), s.user, "", map[string]any{"text": "When dsws_config.2.ws_fp4tofp8_cvt == 1"})
		if got := s.searchForUser(t, map[string]any{"query": "ws_fp4tofp8_cvt ' foo"}).total; got != 0 {
			t.Fatalf("total = %d", got)
		}
	})

	t.Run("should return context that is not shifted by earlier highlights", func(t *testing.T) {
		s := f.searchTeam(t)
		s.doc(t, s.collection(t, s.user, false), s.user, "change", map[string]any{
			"text": "world war two was a very large conflict that involved many nations over six years. Later on, hello world became the canonical first program.",
		})
		got := s.searchForUser(t, map[string]any{"query": "hello world"})
		if len(got.ids) != 1 {
			t.Fatalf("results = %v", got.ids)
		}
		// The earlier "world" is highlighted too, which must not move the
		// start of the slice into the middle of a word.
		if want := " conflict that involved many nations over six years. Later on, <b>hello world</b> became the canonical first program"; got.contexts[0] != want {
			t.Fatalf("context = %q", got.contexts[0])
		}
	})

	t.Run("should return context for text with no word boundaries", func(t *testing.T) {
		s := f.searchTeam(t)
		text := strings.Repeat("abcdefghij", 40)
		s.doc(t, s.collection(t, s.user, false), s.user, "hello world", map[string]any{"text": text})
		got := s.searchForUser(t, map[string]any{"query": "hello world"})
		if len(got.ids) != 1 || got.contexts[0] != text[:250] {
			t.Fatalf("results = %v, context = %q", got.ids, got.contexts)
		}
	})

	t.Run("should correctly handle removal of trailing spaces", func(t *testing.T) {
		s := f.searchTeam(t)
		d := s.doc(t, s.collection(t, s.user, false), s.user, "", map[string]any{"text": "env: some env"})
		s.retitle(t, d, "change")
		if got := s.searchForUser(t, map[string]any{"query": "env: "}).total; got != 1 {
			t.Fatalf("total = %d", got)
		}
	})

	t.Run("should retry as a quoted query when there are no results", func(t *testing.T) {
		s := f.searchTeam(t)
		d := s.doc(t, s.collection(t, s.user, false), s.user, "Platform", map[string]any{"text": "Container orchestration at scale"})
		got := s.searchForUser(t, map[string]any{"query": "chestration"})
		expectResultIDs(t, got.ids, d)
		if got.total != 1 || !strings.Contains(got.contexts[0], "or<b>chestration</b>") {
			t.Fatalf("total = %d, context = %q", got.total, got.contexts[0])
		}
	})

	t.Run("should keep urls separate when retrying as a quoted query", func(t *testing.T) {
		s := f.searchTeam(t)
		d := s.doc(t, s.collection(t, s.user, false), s.user, "Platform", map[string]any{"text": "Container orchestration, see https://example.com for more"})
		expectResultIDs(t, s.searchForUser(t, map[string]any{"query": "https://example.com chestration"}).ids, d)
	})

	t.Run("should retry as a quoted query at the maximum query length", func(t *testing.T) {
		s := f.searchTeam(t)
		query := strings.Repeat("bc", 1000/2)
		d := s.doc(t, s.collection(t, s.user, false), s.user, "Platform", map[string]any{"text": "a" + query})
		expectResultIDs(t, s.searchForUser(t, map[string]any{"query": query}).ids, d)
	})

	t.Run("should not retry as a quoted query for short or stop word queries", func(t *testing.T) {
		s := f.searchTeam(t)
		s.doc(t, s.collection(t, s.user, false), s.user, "Box", map[string]any{"text": "Gather together inside, where it is nothing"})
		for _, query := range []string{"o", "the", "The ", "it is", "to", "in", "not"} {
			if got := s.searchForUser(t, map[string]any{"query": query}).total; got != 0 {
				t.Fatalf("%q: total = %d", query, got)
			}
		}
	})

	t.Run("should not retry as a quoted query when paging past earlier results", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		s.doc(t, c, s.user, "test", map[string]any{"text": "attestation"})
		s.doc(t, c, s.user, "other", map[string]any{"text": "attestation"})
		got := s.searchForUser(t, map[string]any{"query": "test", "offset": 1})
		if len(got.ids) != 0 || got.total != 1 {
			t.Fatalf("results = %v, total = %d", got.ids, got.total)
		}
	})

	t.Run("should return search results from group memberships", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.other, true)
		d := s.doc(t, c, s.other, "group test document", nil)
		s.doc(t, c, s.other, "group test document 2", nil)
		s.groupMembership(t, d, "read_write")
		got := s.searchForUser(t, map[string]any{"query": "group test"})
		expectResultIDs(t, got.ids, d)
		if got.rankings[0] <= 0 {
			t.Fatalf("ranking = %v", got.rankings[0])
		}
	})

	t.Run("should return no results for a user with no collection or document access", func(t *testing.T) {
		s := f.searchTeam(t)
		s.doc(t, s.collection(t, s.other, true), s.other, "test", nil)
		if got := s.searchForUser(t, map[string]any{"query": "test"}); len(got.ids) != 0 || got.total != 0 {
			t.Fatalf("results = %v, total = %d", got.ids, got.total)
		}
	})

	t.Run("should include drafts shared with the user through a group", func(t *testing.T) {
		s := f.searchTeam(t)
		d := s.doc(t, nil, s.other, "group draft test", draft)
		s.groupMembership(t, d, "read")
		expectResultIDs(t, s.searchForUser(t, withFilter(map[string]any{"query": "group draft"}, draftsFilter)).ids, d)
	})
}

func TestNodeSearchTitlesForUser(t *testing.T) {
	f := setup(t)

	t.Run("should return search results from collections", func(t *testing.T) {
		s := f.searchTeam(t)
		d := s.doc(t, s.collection(t, s.user, false), s.user, "test", nil)
		expectResultIDs(t, s.searchTitlesForUser(t, map[string]any{"query": "test"}), d)
	})

	t.Run("should filter to specific collection", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		c1 := s.collection(t, s.user, false)
		d := s.doc(t, c, s.user, "test", nil)
		s.doc(t, s.collection(t, s.user, false), s.user, "test", draft)
		s.doc(t, c1, s.user, "test", nil)
		expectResultIDs(t, s.searchTitlesForUser(t, withFilter(map[string]any{"query": "test"}, collectionFilter(c))), d)
	})

	t.Run("should handle no collections", func(t *testing.T) {
		s := f.searchTeam(t)
		if got := s.searchTitlesForUser(t, map[string]any{"query": "test"}); len(got) != 0 {
			t.Fatalf("results = %v", got)
		}
	})

	for _, c := range []struct {
		name, query string
		titles      []string
		filter      map[string]any
		want        int
	}{
		{"should search only drafts created by user", "test", []string{"test", "test", "test"}, draftsFilter, 1},
		{"should search only published created by user", "test", []string{"test", "test", "test"}, publishedFilter, 1},
		{"should search only archived documents created by user", "test", []string{"test", "test", "test"}, archivedFilter, 1},
		{"should return results from archived and published", "test", []string{"test", "test", "test"}, group("OR", archivedFilter, publishedFilter), 2},
		{"should return results from drafts and published", "draft", []string{"draft", "not draft", "archived not draft"}, group("OR", publishedFilter, draftsFilter), 2},
		{"should include results from drafts and archived", "draft", []string{"draft", "not draft", "archived not draft"}, group("OR", draftsFilter, archivedFilter), 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := f.searchTeam(t)
			s.statuses(t, c.titles...)
			if got := s.searchTitlesForUser(t, withFilter(map[string]any{"query": c.query}, c.filter)); len(got) != c.want {
				t.Fatalf("results = %v", got)
			}
		})
	}

	t.Run("should return search results from group memberships", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.other, true)
		d := s.doc(t, c, s.other, "group title test document", nil)
		s.doc(t, c, s.other, "group title test document 2", nil)
		s.groupMembership(t, d, "read_write")
		expectResultIDs(t, s.searchTitlesForUser(t, map[string]any{"query": "group title"}), d)
	})
}

func TestNodeSearchSorting(t *testing.T) {
	f := setup(t)

	// threeDocs is the Zebra, Alpha and Beta documents of the title cases.
	threeDocs := func(t *testing.T, s *searchTeam) (zebra, alpha, beta *core.Record) {
		c := s.collection(t, s.user, false)
		return s.doc(t, c, s.user, "Zebra Document", nil), s.doc(t, c, s.user, "Alpha Document", nil), s.doc(t, c, s.user, "Beta Document", nil)
	}

	t.Run("should sort search results by title ascending", func(t *testing.T) {
		s := f.searchTeam(t)
		zebra, alpha, beta := threeDocs(t, s)
		expectResultIDs(t, s.searchForUser(t, map[string]any{"sort": "title", "direction": "ASC"}).ids, alpha, beta, zebra)
	})

	t.Run("should sort search results by title descending", func(t *testing.T) {
		s := f.searchTeam(t)
		zebra, alpha, beta := threeDocs(t, s)
		expectResultIDs(t, s.searchForUser(t, map[string]any{"sort": "title", "direction": "DESC"}).ids, zebra, beta, alpha)
	})

	t.Run("should sort search results by createdAt ascending", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		d1 := s.doc(t, c, s.user, "First Document", nil)
		d2 := s.doc(t, c, s.user, "Second Document", nil)
		d3 := s.doc(t, c, s.user, "Third Document", nil)
		s.setDates(t, d1, map[string]string{"createdAt": "2023-01-01", "updatedAt": "2023-12-03"})
		s.setDates(t, d2, map[string]string{"createdAt": "2023-06-01", "updatedAt": "2023-12-02"})
		s.setDates(t, d3, map[string]string{"createdAt": "2023-12-01", "updatedAt": "2023-12-01"})
		expectResultIDs(t, s.searchForUser(t, map[string]any{"sort": "createdAt", "direction": "ASC"}).ids, d1, d2, d3)
	})

	t.Run("should sort search results by updatedAt descending by default", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		d1 := s.doc(t, c, s.user, "Document 1", nil)
		d2 := s.doc(t, c, s.user, "Document 2", nil)
		d3 := s.doc(t, c, s.user, "Document 3", nil)
		s.setDates(t, d1, map[string]string{"updatedAt": "2023-01-01"})
		s.setDates(t, d2, map[string]string{"updatedAt": "2023-12-01"})
		s.setDates(t, d3, map[string]string{"updatedAt": "2023-06-01"})
		expectResultIDs(t, s.searchForUser(t, map[string]any{}).ids, d2, d3, d1)
	})

	// relevance is the documents of the ranking cases: one that matches
	// often but is older, and one that matches once but is recent.
	relevance := func(t *testing.T, s *searchTeam) (relevant, recent *core.Record) {
		c := s.collection(t, s.user, false)
		relevant = s.doc(t, c, s.user, "search search search", map[string]any{"text": "search search search search search"})
		recent = s.doc(t, c, s.user, "unrelated recent", map[string]any{"text": "This document mentions search only once"})
		s.setDates(t, relevant, map[string]string{"updatedAt": "2023-01-01"})
		s.setDates(t, recent, map[string]string{"updatedAt": "2025-12-01"})
		return relevant, recent
	}

	t.Run("should order results by search ranking when query is provided and no explicit sort", func(t *testing.T) {
		s := f.searchTeam(t)
		relevant, recent := relevance(t, s)
		expectResultIDs(t, s.searchForUser(t, map[string]any{"query": "search"}).ids, relevant, recent)
	})

	t.Run("should use explicit sort over search ranking when sort is provided", func(t *testing.T) {
		s := f.searchTeam(t)
		relevant, recent := relevance(t, s)
		expectResultIDs(t, s.searchForUser(t, map[string]any{"query": "search", "sort": "updatedAt", "direction": "DESC"}).ids, recent, relevant)
	})
}

// searchForTeam passes usePopularityBoost: false, which a share's search is
// in Go; a user's search has the boost.
func TestNodeSearchPopularityBoost(t *testing.T) {
	f := setup(t)

	t.Run("should not apply popularity boost when usePopularityBoost is false", func(t *testing.T) {
		s := f.searchTeam(t)
		c := s.collection(t, s.user, false)
		s.doc(t, c, s.user, "guide", map[string]any{"text": "This is a guide that mentions testing once", "popularityScore": 1000})
		relevant := s.doc(t, c, s.user, "testing testing testing", map[string]any{"text": "testing testing testing testing testing", "popularityScore": 0})

		withoutBoost := s.searchForTeam(t, s.share(t, "outlineCollectionId", c.Id), map[string]any{"query": "testing"})
		if len(withoutBoost.ids) != 2 || withoutBoost.ids[0] != relevant.Id {
			t.Fatalf("results without boost = %v", withoutBoost.ids)
		}
		withBoost := s.searchForUser(t, map[string]any{"query": "testing"})
		if len(withBoost.ids) != 2 || withBoost.rankings[0] < withoutBoost.rankings[0] {
			t.Fatalf("rankings with boost = %v, without = %v", withBoost.rankings, withoutBoost.rankings)
		}
	})
}
