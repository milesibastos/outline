package documents

import (
	"errors"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/filter"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// What plugins that act for a user outside the API (such as Slack's
// hooks) use from documents.

// SearchResult is a document found by SearchForUser, with the text around
// the match (the "context" of documents.search, with matches in <b>).
type SearchResult struct {
	Document *policy.Document
	Context  string
}

// SearchForUser is SearchProvider.searchForUser with only a query and a
// limit: the first limit documents the actor may read that match query,
// best first, and how many match. It does not record the search.
func SearchForUser(r *service.Request, query string, limit int) ([]SearchResult, int, error) {
	s := &searchRequest{
		query:     query,
		direction: "DESC",
		schema:    searchFilters(r.Actor.TeamID(), nil),
		page:      api.Pagination{Limit: limit},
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

// CreateSearchQuery is SearchQuery.create: it saves a search made by the
// actor, with the request's auth type as its source. Unlike the searches
// of documents.search, it never updates an earlier one.
func CreateSearchQuery(r *service.Request, query string, results int) error {
	rec, err := records.NewIn(r.E.App, "search_queries")
	if err != nil {
		return err
	}
	source := "app"
	if a, ok := reqctx.ActorFrom(r.Ctx); ok && a.AuthType != "" {
		source = a.AuthType
	}
	rec.Load(map[string]any{
		"teamId": r.Actor.TeamID(), "userId": r.Actor.ID(), "source": source,
		"query": truncate(query, searchQueryLength), "results": results,
	})
	return r.E.App.WithContext(reqctx.WithoutEvent(r.Ctx)).Save(rec)
}

// FindReadable is Document.findByPk(id, { userId }) followed by
// can(user, "read", document): the document, or nil when there is none
// (templates included) or the actor may not read it.
func FindReadable(r *service.Request, id string) (*policy.Document, error) {
	doc, err := Load(r, r.E.App, id, "read", false)
	if ae := (*api.Error)(nil); errors.As(err, &ae) && ae.ID == "authorization_error" {
		return nil, nil
	}
	return doc, err
}
