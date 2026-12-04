package documents_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
)

// searchTitles returns the titles of a search's results.
func searchTitles(data []map[string]any) []string {
	docs := make([]map[string]any, len(data))
	for i, item := range data {
		docs[i], _ = item["document"].(map[string]any)
	}
	return titles(docs)
}

func TestSearch(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	report := f.doc(t, f.open, f.admin, "Quarterly report", map[string]any{"text": "Revenue grew in the north region. Value=42x"})
	f.doc(t, f.open, f.admin, "Meeting notes", map[string]any{"text": "We discussed the quarterly roadmap"})
	child := f.doc(t, f.open, f.admin, "Child", map[string]any{"text": "A quarterly appendix", "parentDocumentId": report.Id})
	f.doc(t, f.closed, f.admin, "Secret quarterly plan", nil)
	f.doc(t, f.open, f.admin, "Quarterly draft", map[string]any{"publishedAt": ""})
	f.doc(t, f.open, f.member, "My quarterly draft", map[string]any{"publishedAt": ""})

	// Title matches rank first, and the member sees their own draft only.
	res := member.Post("/api/documents.search", map[string]any{"query": "quarterly"}).Expect(t, http.StatusOK)
	data := res.List()
	if got := searchTitles(data); len(got) != 4 || got[0] != "My quarterly draft" && got[0] != "Quarterly report" ||
		!slices.Contains(got, "Meeting notes") || !slices.Contains(got, "Child") {
		t.Fatalf("unexpected results %v", got)
	}
	if res.JSON["pagination"].(map[string]any)["total"] != float64(4) || len(res.JSON["policies"].([]any)) != 4 {
		t.Fatalf("unexpected pagination or policies %v", res.JSON)
	}
	for _, item := range data {
		if item["ranking"].(float64) <= 0 {
			t.Fatalf("expected a positive ranking, got %v", item)
		}
	}
	if i := slices.Index(searchTitles(data), "Meeting notes"); data[i]["context"] != "We discussed the <b>quarterly</b>" {
		t.Fatalf("unexpected context %v", data[i]["context"])
	}
	if f.count(t, "search_queries", dbx.HashExp{"userId": f.member.Id, "query": "quarterly", "results": 4}) != 1 {
		t.Fatal("expected the search recorded")
	}

	// A refined search updates the record, and later pages are not recorded.
	member.Post("/api/documents.search", map[string]any{"query": "quarterly report"}).Expect(t, http.StatusOK)
	member.Post("/api/documents.search", map[string]any{"query": "quarterly", "offset": 1}).Expect(t, http.StatusOK)
	if f.count(t, "search_queries", dbx.HashExp{"userId": f.member.Id}) != 1 ||
		f.count(t, "search_queries", dbx.HashExp{"query": "quarterly report"}) != 1 {
		t.Fatal("expected one record with the refined query")
	}

	// A page past the last still counts the matches.
	if res := member.Post("/api/documents.search", map[string]any{"query": "quarterly", "offset": 10}).Expect(t, http.StatusOK); len(res.List()) != 0 || res.JSON["pagination"].(map[string]any)["total"] != float64(4) {
		t.Fatalf("unexpected page past the last %v", res.JSON)
	}

	// The last word matches as a prefix, and the rest must all match.
	if got := searchTitles(member.Post("/api/documents.search", map[string]any{"query": "north reg"}).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"Quarterly report"}) {
		t.Fatalf("unexpected prefix results %v", got)
	}

	// Phrases, punctuation and text the tokenizer splits.
	for _, q := range []string{`"north region"`, "Value=42x", "=42", `say "hi`, "c++ -- !!"} {
		member.Post("/api/documents.search", map[string]any{"query": q}).Expect(t, http.StatusOK)
	}

	// Each exclusion nests the query deeper, past what FTS5 parses.
	member.Post("/api/documents.search", map[string]any{"query": "x" + strings.Repeat(" -b", 330)}).Expect(t, http.StatusBadRequest)
	if got := searchTitles(member.Post("/api/documents.search", map[string]any{"query": "e=42"}).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"Quarterly report"}) {
		t.Fatalf("expected a literal match when the terms match nothing, got %v", got)
	}

	// Filters, with documentId matching the document's descendants.
	data = member.Post("/api/documents.search", map[string]any{"query": "quarterly", "sort": "title", "direction": "ASC",
		"filters": []any{map[string]any{"field": "documentId", "operator": "eq", "value": report.Id}}}).Expect(t, http.StatusOK).List()
	if got := searchTitles(data); !slices.Equal(got, []string{"Child", "Quarterly report"}) {
		t.Fatalf("unexpected subtree results %v", got)
	}
	if got := searchTitles(member.Post("/api/documents.search", map[string]any{"query": "quarterly", "documentId": child.Id}).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"Child"}) {
		t.Fatalf("unexpected legacy documentId results %v", got)
	}
	if got := searchTitles(member.Post("/api/documents.search", map[string]any{"query": "quarterly", "statusFilter": []string{"draft"}}).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"My quarterly draft"}) {
		t.Fatalf("unexpected draft results %v", got)
	}
	member.Post("/api/documents.search", map[string]any{"query": "x", "collectionId": f.open.Id, "filters": []any{}}).Expect(t, http.StatusBadRequest)
	member.Post("/api/documents.search", map[string]any{"query": "x", "collectionId": f.closed.Id}).Expect(t, http.StatusForbidden)
	member.Post("/api/documents.search", map[string]any{"query": "x", "sort": "popularityScore"}).Expect(t, http.StatusBadRequest)

	// Document.findByPk does not find templates.
	template := f.doc(t, f.open, f.admin, "Template", map[string]any{"template": true})
	member.Post("/api/documents.search", map[string]any{"query": "x", "documentId": template.Id}).Expect(t, http.StatusForbidden)

	// Without a query, every readable document, without ranking.
	data = member.Post("/api/documents.search", map[string]any{"collectionId": f.open.Id, "limit": 2}).Expect(t, http.StatusOK).List()
	if len(data) != 2 || data[0]["ranking"] != nil || data[0]["context"] != nil {
		t.Fatalf("unexpected results without a query %v", data)
	}
}

// A query of only exclusions has no term FTS5 can match, but to_tsquery
// keeps them, so it is still tried again as literal text.
func TestSearchExclusionsOnly(t *testing.T) {
	f := setup(t)
	f.doc(t, f.open, f.admin, "Deploy", map[string]any{"text": "Run git push --force with care"})
	if got := searchTitles(f.as(t, f.member).Post("/api/documents.search", map[string]any{"query": "--force"}).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"Deploy"}) {
		t.Fatalf("expected a literal match of the exclusion, got %v", got)
	}

	// Exclusions after only stop words follow the stop word, as FTS5
	// cannot match them alone.
	f.doc(t, f.open, f.admin, "Release", map[string]any{"text": "Ship the release"})
	f.doc(t, f.open, f.admin, "Draft plan", map[string]any{"text": "The draft of the plan"})
	if got := searchTitles(f.as(t, f.member).Post("/api/documents.search", map[string]any{"query": "the -draft"}).Expect(t, http.StatusOK).List()); !slices.Contains(got, "Release") || slices.Contains(got, "Draft plan") {
		t.Fatalf("expected the documents without draft, got %v", got)
	}
}

func TestSearchTitles(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	f.doc(t, f.open, f.admin, "Quarterly report", nil)
	f.doc(t, f.open, f.admin, "Annual report", nil)
	f.doc(t, f.closed, f.admin, "Secret report", nil)

	data := member.Post("/api/documents.search_titles", map[string]any{"query": "REPORT", "sort": "title", "direction": "ASC"}).Expect(t, http.StatusOK).List()
	if got := titles(data); !slices.Equal(got, []string{"Annual report", "Quarterly report"}) {
		t.Fatalf("unexpected titles %v", got)
	}
	if got := titles(member.Post("/api/documents.search_titles", map[string]any{"query": "terly"}).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"Quarterly report"}) {
		t.Fatalf("expected a match inside the title, got %v", got)
	}
	member.Post("/api/documents.search_titles", map[string]any{"query": "  "}).Expect(t, http.StatusBadRequest)

	// Letter case is folded beyond ASCII, and short queries still match.
	f.doc(t, f.open, f.admin, "Отчёт за квартал", nil)
	if got := titles(member.Post("/api/documents.search_titles", map[string]any{"query": "отчёт"}).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"Отчёт за квартал"}) {
		t.Fatalf("expected a match in any letter case, got %v", got)
	}
	if got := titles(member.Post("/api/documents.search_titles", map[string]any{"query": "AN", "sort": "title", "direction": "ASC"}).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{"Annual report"}) {
		t.Fatalf("expected a short query to match, got %v", got)
	}

	// A shareId is validated, then left unused.
	member.Post("/api/documents.search_titles", map[string]any{"query": "x", "shareId": "abc"}).Expect(t, http.StatusOK)
	member.Post("/api/documents.search_titles", map[string]any{"query": "x", "shareId": "share_id"}).Expect(t, http.StatusBadRequest)
}
