package documents_test

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// TestSearchFiltersNode ports the buildSearchWhere and
// expandDocumentIdInFilter cases of server/models/helpers/Filters.test.ts
// through documents.search: Go builds the search's where clause from the
// same schema, so each case checks the results instead of the clause.
func TestSearchFiltersNode(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	with := func(extra map[string]any) map[string]any {
		out := map[string]any{"text": "quarterly"}
		maps.Copy(out, extra)
		return out
	}
	a := f.doc(t, f.open, f.admin, "A", with(map[string]any{"collaboratorIds": []string{f.admin.Id}}))
	a1 := f.doc(t, f.open, f.admin, "A1", with(map[string]any{"parentDocumentId": a.Id, "collaboratorIds": []string{f.other.Id}}))
	b := f.doc(t, f.open, f.admin, "B", with(map[string]any{"collaboratorIds": []string{f.viewer.Id}}))
	b1 := f.doc(t, f.open, f.admin, "B1", with(map[string]any{"parentDocumentId": b.Id}))
	f.doc(t, f.open, f.admin, "Archived", with(map[string]any{"archivedAt": types.NowDateTime()}))
	f.doc(t, f.open, f.member, "Draft", with(map[string]any{"publishedAt": ""}))
	old := f.doc(t, f.open, f.admin, "Old", with(nil))
	f.touch(t, old, "2020-01-01 00:00:00.000Z")

	search := func(t *testing.T, nodes ...map[string]any) []string {
		t.Helper()
		res := member.Post("/api/documents.search", map[string]any{"query": "quarterly", "sort": "title", "direction": "ASC", "filters": nodes}).Expect(t, http.StatusOK)
		return searchTitles(res.List())
	}

	t.Run("maps userId eq to collaboratorIds @> ARRAY[value]", func(t *testing.T) {
		expectList(t, search(t, leaf("userId", "eq", f.other.Id)), "A1")
	})
	t.Run("maps userId in to collaboratorIds && ARRAY[...values] (any-of)", func(t *testing.T) {
		expectList(t, search(t, leaf("userId", "in", []string{f.other.Id, f.viewer.Id})), "A1", "B")
	})
	t.Run("converts collectionId eq via the standard leaf conversion", func(t *testing.T) {
		// A user's search includes archived documents unless filtered.
		expectList(t, search(t, leaf("collectionId", "eq", f.open.Id)), "A", "A1", "Archived", "B", "B1", "Draft", "Old")
	})
	t.Run("converts archivedAt isNotNull", func(t *testing.T) {
		expectList(t, search(t, leaf("archivedAt", "isNotNull", nil)), "Archived")
	})
	t.Run("converts a published-shape AND group", func(t *testing.T) {
		expectList(t, search(t, group("AND", leaf("archivedAt", "isNull", nil), leaf("publishedAt", "isNotNull", nil))), "A", "A1", "B", "B1", "Old")
	})
	t.Run("converts an OR group of statuses", func(t *testing.T) {
		expectList(t, search(t, group("OR",
			leaf("archivedAt", "isNotNull", nil),
			group("AND", leaf("archivedAt", "isNull", nil), leaf("publishedAt", "isNull", nil)))), "Archived", "Draft")
	})
	t.Run("converts updatedAt gte with an ISO duration to a literal", func(t *testing.T) {
		got := search(t, leaf("updatedAt", "gte", "-P7D"))
		if slices.Contains(got, "Old") || !slices.Contains(got, "A") {
			t.Fatalf("found %v", got)
		}
	})
	t.Run("delegates non-search-specific fields to the standard leaf builder", func(t *testing.T) {
		expectList(t, search(t, leaf("title", "contains", "1")), "A1", "B1")
	})
	t.Run("rejects userId with a non-eq/in operator", func(t *testing.T) {
		member.Post("/api/documents.search", map[string]any{"query": "quarterly", "filters": []any{leaf("userId", "neq", f.other.Id)}}).Expect(t, http.StatusBadRequest)
	})

	t.Run("replaces a top-level documentId eq leaf with id in", func(t *testing.T) {
		expectList(t, search(t, leaf("documentId", "eq", a.Id)), "A", "A1")
	})
	t.Run("replaces a documentId leaf inside an AND group", func(t *testing.T) {
		expectList(t, search(t, group("AND", leaf("title", "eq", "A1"), leaf("documentId", "eq", a.Id))), "A1")
	})
	t.Run("replaces a documentId in leaf with the deduped union of expansions", func(t *testing.T) {
		expectList(t, search(t, leaf("documentId", "in", []string{a.Id, a1.Id, b1.Id})), "A", "A1", "B1")
	})
	t.Run("replaces multiple documentId leaves, including inside OR groups", func(t *testing.T) {
		expectList(t, search(t, group("OR", leaf("documentId", "eq", a.Id), leaf("documentId", "eq", b.Id))), "A", "A1", "B", "B1")
	})
	t.Run("falls back to the raw id when no expansion is present", func(t *testing.T) {
		// Go authorizes every document the filters name, so an unknown id
		// is refused rather than matching nothing.
		member.Post("/api/documents.search", map[string]any{"query": "quarterly",
			"filters": []any{leaf("documentId", "eq", "00000000-0000-4000-8000-000000000000")}}).Expect(t, http.StatusForbidden)
	})
	t.Run("leaves non-documentId leaves untouched", func(t *testing.T) {
		expectList(t, search(t, leaf("title", "eq", "B")), "B")
	})
}
