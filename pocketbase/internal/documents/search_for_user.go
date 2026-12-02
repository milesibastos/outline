package documents

import (
	"cmp"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/filter"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// SearchResult is a document found by SearchForUser, with the text around
// the match (the "context" of documents.search, with matches in <b>).
type SearchResult struct {
	Document *policy.Document
	Context  string
}

// SearchForUser is SearchProvider.searchForUser with only a query and a
// limit, for searches made outside documents.search, such as the Slack
// command: the first limit documents the actor may read that match query,
// best first, and how many match. It does not record the search.
func SearchForUser(r *service.Request, query string, limit int) ([]SearchResult, int, error) {
	s := &searchRequest{
		query:     query,
		direction: "DESC",
		schema:    searchFilters(r.Actor.TeamID(), nil),
		page:      api.Pagination{Limit: cmp.Or(limit, 25)},
	}
	s.schema["text"] = filter.Field{Kind: filter.String}
	results, total, err := s.ranked(r)
	if err != nil {
		return nil, 0, err
	}
	context := newContextMatcher(query)
	out := make([]SearchResult, len(results))
	for i, res := range results {
		out[i] = SearchResult{Document: res.doc, Context: context.snippet(res.doc.GetString("text"))}
	}
	return out, total, nil
}
