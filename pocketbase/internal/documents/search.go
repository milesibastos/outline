package documents

import (
	"cmp"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/filter"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/shares"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file is documents.search and documents.search_titles, with
// PostgresSearchProvider's queries on the FTS5 tables of
// 1764612100_outline_search.go. See "Search" in doc.go.

const (
	// maxQueryLength is PostgresSearchProvider.maxQueryLength.
	maxQueryLength = 1000

	// maxContainsMatches caps the quoted phrases and URLs matched as
	// literal text.
	maxContainsMatches = 3

	// searchQueryLength is how much of a query search_queries keeps.
	searchQueryLength = 255

	// minTrigramLength is the shortest text the trigram index matches.
	minTrigramLength = 3

	// searchQueryWindow is SearchQuery.recencyWindow: a search refining the
	// previous one within it updates that record instead of adding one.
	searchQueryWindow = 30 * time.Second
)

// searchSortColumns are SortFilter's values.
var searchSortColumns = []string{"createdAt", "updatedAt", "title"}

// searchFilters is documentSearchFilter: documentId matches the document
// and its descendants, as subtrees lists them (expandDocumentIdLeaves).
func searchFilters(teamID string, subtrees map[string][]string) filter.Schema {
	s := listFilters(teamID)
	s["documentId"] = filter.Field{Kind: filter.UUID, Operators: []string{"eq", "in"}, Match: func(ids []string) dbx.Expression {
		var all []string
		for _, id := range ids {
			all = append(all, subtrees[id]...)
		}
		return dbx.In("documents.id", list.ToInterfaceSlice(all)...)
	}}
	return s
}

// searchRequest is the body shared by the search endpoints
// (BaseSearchSchema with sort and direction).
type searchRequest struct {
	query string

	// sort is "" when not sent, which ranks by relevance.
	sort, direction string

	// filters are the filters, or the deprecated parameters, ANDed.
	filters []filter.Node

	// schema is the filters' schema with the text column, which the server
	// matches quoted phrases on.
	schema filter.Schema
	page   api.Pagination

	// share is the public share searched, nil for a member's search.
	share *shares.Public

	// teamID is the share's team, else the actor's.
	teamID string
}

// readSearch reads a search of what the actor can read, or of share when
// set, which a caller who is not signed in may search. requireQuery refuses
// a query with no text, as search_titles' schema does before it validates
// the sort and filters, and so before the filters are authorized.
func readSearch(r *service.Request, b api.Body, share *shares.Public, requireQuery bool) (*searchRequest, error) {
	s := &searchRequest{share: share, teamID: r.Actor.TeamID()}
	if share != nil {
		s.teamID = share.Share.GetString("teamId")
	}

	// The pagination middleware runs before the schema is validated.
	var err error
	if s.page, err = api.Paginate(r.E, b); err != nil {
		return nil, err
	}
	if requireQuery {
		// query is z.string().refine(non-blank): a string, then not blank.
		if received := zodType(b, "query"); received != "string" {
			return nil, api.ValidationError("query: Invalid input: expected string, received %s", received)
		}
	}
	if s.query, err = b.String("query"); err != nil {
		return nil, err
	}
	if requireQuery && strings.TrimSpace(s.query) == "" {
		return nil, api.ValidationError("query: Invalid input")
	}
	if s.sort, _, err = b.OneOf("sort", searchSortColumns...); err != nil {
		return nil, err
	}
	if s.direction, _, err = b.OneOf("direction", "ASC", "DESC"); err != nil {
		return nil, err
	}
	s.direction = cmp.Or(s.direction, "DESC")

	// The snippet sizes are accepted, but the Postgres provider ignores
	// them too.
	for _, key := range []string{"snippetMinWords", "snippetMaxWords"} {
		if _, _, err := api.Get[float64](b, key); err != nil {
			return nil, err
		}
	}

	subtrees := map[string][]string{}
	s.schema = searchFilters(s.teamID, subtrees)
	filters, err := readFilters(b, s.schema)
	switch {
	case err != nil:
		return nil, err
	case filters == nil:
		s.filters, err = legacySearchFilters(b)
		if err != nil {
			return nil, err
		}
	case slices.ContainsFunc([]string{"collectionId", "userId", "documentId", "dateFilter", "statusFilter"}, b.Has):
		return nil, api.ValidationError("filters cannot be combined with deprecated parameters collectionId, userId, documentId, dateFilter, or statusFilter")
	default:
		s.filters = []filter.Node{*filters}
	}
	s.schema["text"] = filter.Field{Kind: filter.String}
	if share != nil {
		return s, s.scopeToShare(r, subtrees)
	}

	// authorizeFilterFields and expandDocumentIdLeaves: the actor must read
	// the collections and documents the filters name.
	all := filter.Combine(s.filters)
	if err := authorizeFilterCollections(r, all, ""); err != nil {
		return nil, err
	}
	ids := list.ToUniqueStringSlice(filter.Values(all, "documentId"))
	if len(ids) == 0 {
		return s, nil
	}
	app := r.E.App
	recs, err := findFilterDocuments(app, ids)
	if err != nil {
		return nil, err
	}
	docs, err := policy.LoadDocuments(app, r.Actor, recs, false)
	if err != nil {
		return nil, err
	}
	if len(docs) < len(ids) {
		return nil, api.AuthorizationError()
	}
	for _, d := range docs {
		// Document.findByPk never finds templates, so naming one is the
		// authorization error of a missing document.
		if d.GetBool("template") || !policy.CanDocument(r.Actor, "read", d) {
			return nil, api.AuthorizationError()
		}
	}
	return s, addSubtrees(app, recs, subtrees)
}

// findFilterDocuments finds the live documents of the documentId filters.
func findFilterDocuments(app core.App, ids []string, where ...dbx.Expression) ([]*core.Record, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	return app.FindRecordsByIds(documentsName, ids, func(q *dbx.SelectQuery) error {
		q.AndWhere(dbx.HashExp{"deletedAt": ""})
		for _, w := range where {
			q.AndWhere(w)
		}
		return nil
	})
}

// addSubtrees is the expansion of expandDocumentIdLeaves: each document's
// id with its descendants'.
func addSubtrees(app core.App, docs []*core.Record, subtrees map[string][]string) error {
	for _, d := range docs {
		children, err := childDocumentIDs(app, d.Id, "")
		if err != nil {
			return err
		}
		subtrees[d.Id] = append([]string{d.Id}, children...)
	}
	return nil
}

// legacySearchFilters is legacyParamsToFilter for the deprecated search
// parameters.
func legacySearchFilters(b api.Body) ([]filter.Node, error) {
	var leaves []filter.Node
	for _, key := range []string{"userId", "collectionId", "documentId"} {
		id, err := b.OptionalUUID(key)
		if err != nil {
			return nil, err
		}
		if id != "" {
			leaves = append(leaves, filter.Condition(key, "eq", id))
		}
	}
	dateFilter, err := readDateFilter(b)
	if err != nil {
		return nil, err
	}
	if dateFilter != "" {
		leaves = append(leaves, filter.Condition("updatedAt", "gte", dateFilters[dateFilter]))
	}
	statusFilter, _, err := api.Get[[]string](b, "statusFilter")
	if err != nil {
		return nil, err
	}

	// statusToFilter.
	var shapes []filter.Node
	for _, status := range statusFilter {
		switch status {
		case "archived":
			shapes = append(shapes, filter.Condition("archivedAt", "isNotNull", nil))
		case "published":
			shapes = append(shapes, filter.Group("AND",
				filter.Condition("archivedAt", "isNull", nil), filter.Condition("publishedAt", "isNotNull", nil)))
		case "draft":
			shapes = append(shapes, filter.Group("AND",
				filter.Condition("archivedAt", "isNull", nil), filter.Condition("publishedAt", "isNull", nil)))
		default:
			return nil, api.ValidationError("statusFilter: Invalid option")
		}
	}
	if n := filter.Join("OR", shapes); n != nil {
		leaves = append(leaves, *n)
	}
	return leaves, nil
}

// scope is PostgresSearchProvider.buildWhere for the actor, with extra
// conditions: documents they can read, drafts only their own or ones they
// are a member of, without templates and trial imports.
func (s *searchRequest) scope(actor *policy.Actor, extra ...filter.Node) (query, error) {
	var q query
	if s.share != nil {
		q = s.shareScope()
	} else {
		q = query{includeDrafts: true, where: []dbx.Expression{listable, readable(actor.ID())}}
	}
	if n := filter.Combine(slices.Concat(s.filters, extra)); n != nil {
		exp, err := filter.Where(n, s.schema)
		if err != nil {
			return q, err
		}
		q.where = append(q.where, exp)
	}
	return q, nil
}

// order is the requested sort, by updatedAt when none was sent.
func (s *searchRequest) order() []string {
	return orderBy(documentsName, cmp.Or(s.sort, "updatedAt"), s.direction)
}

// --- documents.search_titles -----------------------------------------------

func (h *handlers) searchTitles(r *service.Request, b api.Body) error {
	// search_titles accepts a shareId too, but does not use it.
	if _, err := shares.ReadID(b, "shareId", true); err != nil {
		return err
	}
	s, err := readSearch(r, b, nil, true)
	if err != nil {
		return err
	}
	q, err := s.scope(r.Actor)
	if err != nil {
		return err
	}
	q.where = append(q.where, titleContains(s.query))
	q.order = s.order()
	docs, err := q.find(r, s.page.Offset, s.page.Limit)
	if err != nil {
		return err
	}
	return respondList(r, docs, s.page.Info())
}

// titleContains matches titles that contain text in any letter case, as
// iLike does. The trigram index folds case beyond ASCII but matches only
// text of 3 characters or more; shorter text is compared with instr, whose
// lower() folds ASCII only.
func titleContains(text string) dbx.Expression {
	if utf8.RuneCountInString(text) < minTrigramLength {
		return dbx.NewExp("instr(lower([[documents.title]]), lower({:titleText})) > 0", dbx.Params{"titleText": text})
	}
	return dbx.NewExp(`[[documents.id]] IN (
		SELECT m.id FROM _documents_title_trgm JOIN _documents_search_ids m ON m.rid = _documents_title_trgm.rowid
		WHERE _documents_title_trgm MATCH {:titleText}
	)`, dbx.Params{"titleText": `"` + strings.ReplaceAll(text, `"`, `""`) + `"`})
}

// zodType is the type zod names as received in "Invalid input: expected
// …, received …" for the body key: undefined when the key is missing.
func zodType(b api.Body, key string) string {
	if !b.Has(key) {
		return "undefined"
	}
	v, _, _ := api.Get[any](b, key)
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	case []any:
		return "array"
	}
	return "object"
}

// --- documents.search ------------------------------------------------------

func (h *handlers) search(r *service.Request, b api.Body) error {
	startedAt := time.Now()
	var share *shares.Public
	var shareID string
	if b.Set("shareId") {
		var err error
		if shareID, err = shares.ReadID(b, "shareId", false); err != nil {
			return err
		}
		if share, err = shares.LoadForRequest(r.E, h.deps.Auth, shareID, ""); err != nil {
			return err
		}
		if share.Share.GetString("documentId") != "" && !share.Share.GetBool("includeChildDocuments") {
			return api.InvalidRequestError("Child documents cannot be searched")
		}
	} else if r.Actor == nil {
		return api.AuthenticationError("Authentication error")
	}
	s, err := readSearch(r, b, share, false)
	if err != nil {
		return err
	}
	results, total, err := s.ranked(r)
	if err != nil {
		return err
	}

	docs := make([]*policy.Document, len(results))
	for i, res := range results {
		docs[i] = res.doc
	}
	isPublic := false
	if share != nil {
		if isPublic, err = cannotReadShare(r, share); err != nil {
			return err
		}
	}
	var presented []map[string]any
	if isPublic {
		// documents.search presents public results without includeUpdatedAt,
		// whatever the share's showLastUpdated.
		opts := share.PresentOptions(shareID, *h.deps.Files)
		opts.IncludeUpdatedAt = false
		presented = make([]map[string]any, len(docs))
		for i, d := range docs {
			if presented[i], err = r.Present.PublicDocument(r.Ctx, d.Record, opts); err != nil {
				return err
			}
		}
	} else if presented, err = r.Present.Documents(r.Ctx, docs, present.DocumentOptions{}); err != nil {
		return err
	}
	var context *contextMatcher
	if s.query != "" {
		context = newContextMatcher(s.query)
	}
	data := make([]any, len(results))
	for i, res := range results {
		item := map[string]any{"document": presented[i]}
		if context != nil {
			item["ranking"] = res.ranking
			item["context"] = context.snippet(res.doc.GetString("text"))
		}
		data[i] = item
	}

	// Later pages of the same search are not recorded again.
	if s.query != "" && s.page.Offset == 0 {
		var recordedShare string
		if share != nil {
			recordedShare = share.Share.Id
		}
		if err := recordSearchQuery(r, s.teamID, recordedShare, s.query, total, time.Since(startedAt)); err != nil {
			r.E.App.Logger().Warn("Failed to record search query", "error", err)
		}
	}
	var policies any
	if r.Actor != nil {
		policies = policy.DocumentPolicies(r.Actor, docs)
	}
	return api.OK(r.E, map[string]any{
		"pagination": s.page.Page(total),
		"data":       data,
		"policies":   policies,
	})
}

// searchResult is a document found by a search, with its ranking.
type searchResult struct {
	doc     *policy.Document
	ranking float64
}

// ranked is PostgresSearchProvider.rankedSearch: a page of the documents
// matching the query, best first, and how many match. A query that matches
// nothing is tried again as a phrase, which matches it as literal text,
// unless it is shorter than two characters or only stop words. An empty
// page past the first still follows earlier matches, so it is not retried.
func (s *searchRequest) ranked(r *service.Request) ([]searchResult, int, error) {
	text := parseQuery(s.query)
	results, total, err := s.run(r, text)
	if err != nil || total > 0 || s.query == "" || strings.Contains(s.query, `"`) {
		return results, total, err
	}

	// URLs already match as literal text, so only the remaining text is
	// quoted.
	rest := strings.Join(strings.Fields(removeURLs(s.query, text.urls)), " ")
	rest = strings.TrimSpace(truncate(rest, maxQueryLength-2))
	if utf8.RuneCountInString(rest) < 2 || onlyStopWords(rest) {
		return results, total, nil
	}
	return s.run(r, parseQuery(strings.Join(append([]string{`"` + rest + `"`}, text.urls...), " ")))
}

// run is runRankedSearch and countResults.
func (s *searchRequest) run(r *service.Request, text textQuery) ([]searchResult, int, error) {
	var contains []filter.Node
	for _, phrase := range text.contains {
		contains = append(contains, filter.Group("OR",
			filter.Condition("title", "contains", phrase), filter.Condition("text", "contains", phrase)))
	}

	// Node still runs the query when there is nothing to match, so its
	// filters can fail.
	scope, err := s.scope(r.Actor, contains...)
	if err != nil {
		return nil, 0, err
	}
	if s.query != "" && text.fullText && text.match == "" {
		// No term to match, as to_tsquery gives for punctuation alone.
		return nil, 0, nil
	}
	app := r.E.App
	cols := []string{"documents.id AS id", "count(*) OVER () AS total"}
	q := app.DB().Select().From(documentsName).Where(scope.conditions(r.Actor))
	order := s.order()
	if s.query != "" && s.sort == "" {
		// buildFindOptions: a query without a sort orders by relevance, then
		// the latest update, whatever the direction.
		order = orderBy(documentsName, "updatedAt", "DESC")
	}
	if s.query != "" && text.match != "" {
		// search ranks the documents matching the terms; documents that
		// only match quoted phrases rank 0. Its columns are named apart from
		// the documents' ones, which filters use unqualified. bm25 is
		// negative and lower is better, so its negation ranks like ts_rank,
		// with the popularity boost. A share's search has none, as
		// searchForTeam passes usePopularityBoost: false.
		typ := "LEFT JOIN"
		if text.fullText {
			typ = "JOIN"
		}
		q.Join(typ, `(
			SELECT m.id AS searchId, -bm25(_documents_fts, 10.0, 2.0, 1.0) AS searchRank
			FROM _documents_fts JOIN _documents_search_ids m ON m.rid = _documents_fts.rowid
			WHERE _documents_fts MATCH {:match}
		) search`, dbx.NewExp("search.searchId = [[documents.id]]", dbx.Params{"match": text.match}))
		rank := "search.searchRank * (1 + 0.25 * ln(1 + max(documents.popularityScore, 0)))"
		if s.share != nil {
			rank = "search.searchRank"
		}
		cols = append(cols, "coalesce("+rank+", 0) AS ranking")
		if s.sort == "" {
			order = []string{"ranking DESC", "[[documents.updatedAt]] DESC"}
		} else {
			order = append(order, "ranking DESC")
		}
	}

	var rows []struct {
		ID      string  `db:"id"`
		Total   int     `db:"total"`
		Ranking float64 `db:"ranking"`
	}
	err = q.Select(cols...).OrderBy(order...).Offset(int64(s.page.Offset)).Limit(int64(s.page.Limit)).All(&rows)
	if err != nil {
		return nil, 0, searchError(err)
	}
	if len(rows) == 0 {
		// A page past the last still reports how many match.
		total := 0
		if s.page.Offset > 0 {
			err = q.Select("count(*)").OrderBy().Offset(0).Limit(-1).Row(&total)
		}
		return nil, total, searchError(err)
	}

	ids := make([]string, len(rows))
	rankings := make(map[string]float64, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
		rankings[row.ID] = row.Ranking
	}
	recs, err := app.FindRecordsByIds(documentsName, ids)
	if err != nil {
		return nil, 0, err
	}
	docs, err := policy.LoadDocuments(app, r.Actor, recs, false)
	if err != nil {
		return nil, 0, err
	}
	sortByIDs(docs, ids)
	results := make([]searchResult, len(docs))
	for i, d := range docs {
		results[i] = searchResult{doc: d, ranking: rankings[d.Id]}
	}
	return results, rows[0].Total, nil
}

// searchError is the validation error Outline gives a query the full-text
// parser refuses. Queries are quoted term by term, so a syntax error is a
// safety net, but a long run of exclusions nests each NOT one level deeper
// than FTS5 allows (256).
func searchError(err error) error {
	if err == nil {
		return nil
	}
	if msg := err.Error(); strings.Contains(msg, "fts5: syntax error") || strings.Contains(msg, "fts5 expression tree is too large") {
		return api.ValidationError("Invalid search query")
	}
	return err
}

// recordSearchQuery is SearchQuery.record: a search that refines the
// actor's previous one in the team, made from the same source on the same
// share (shareID, "" for none) within the recency window, updates it.
func recordSearchQuery(r *service.Request, teamID, shareID, query string, results int, took time.Duration) error {
	app := r.E.App
	source := "app"
	if a, ok := reqctx.ActorFrom(r.Ctx); ok && a.AuthType != "" {
		source = a.AuthType
	}
	query = truncate(query, searchQueryLength)
	since := types.NowDateTime().Add(-searchQueryWindow).String()
	var existing []*core.Record
	err := app.RecordQuery("search_queries").
		AndWhere(dbx.HashExp{"teamId": teamID, "userId": r.Actor.ID(), "shareId": shareID, "source": source}).
		AndWhere(dbx.NewExp("[[createdAt]] >= {:since}", dbx.Params{"since": since})).
		OrderBy("[[createdAt]] DESC").Limit(1).All(&existing)
	if err != nil {
		return err
	}
	var rec *core.Record
	if len(existing) > 0 && (strings.HasPrefix(query, existing[0].GetString("query")) || strings.HasPrefix(existing[0].GetString("query"), query)) {
		rec = existing[0]
	} else {
		if rec, err = records.NewIn(app, "search_queries"); err != nil {
			return err
		}
		rec.Set("teamId", teamID)
		rec.Set("userId", r.Actor.ID())
		rec.Set("shareId", shareID)
		rec.Set("source", source)
	}
	rec.Set("query", query)
	rec.Set("results", results)
	rec.Set("duration", took.Milliseconds())
	return app.SaveWithContext(reqctx.WithoutEvent(r.Ctx), rec)
}

// --- Query parsing ---------------------------------------------------------

var (
	urlRe    = regexp.MustCompile(`(?i)https?://\S+`)
	quotedRe = regexp.MustCompile(`"([^"]*)"`)

	// tokenRe splits a query into quoted phrases and words.
	tokenRe = regexp.MustCompile(`"[^"]*"|\S+`)
)

// textQuery is a search query split as buildQueryWhere does it.
type textQuery struct {
	// match is the FTS5 query for the whole query, "" when it has no term.
	match string

	// fullText is whether documents must match it, or only rank by it.
	fullText bool

	// contains are the quoted phrases and URLs, matched as literal text in
	// the title or text.
	contains []string
	urls     []string
}

// parseQuery splits a query. URLs are found in the whole query and only the
// rest is cut to maxQueryLength, as buildQueryWhere does, so a long query
// keeps its URLs.
func parseQuery(query string) textQuery {
	t := textQuery{match: ftsQuery(truncate(query, maxQueryLength)), urls: urlRe.FindAllString(query, -1)}
	rest := truncate(removeURLs(query, t.urls), maxQueryLength)
	for _, m := range quotedRe.FindAllStringSubmatch(rest, -1) {
		t.contains = append(t.contains, m[1])
	}
	t.contains = append(t.contains, t.urls...)
	t.contains = t.contains[:min(len(t.contains), maxContainsMatches)]
	t.fullText = strings.TrimSpace(quotedRe.ReplaceAllString(rest, "")) != "" || len(t.contains) == 0
	return t
}

func removeURLs(q string, urls []string) string {
	for _, u := range urls {
		q = strings.Replace(q, u, " ", 1)
	}
	return q
}

// ftsQuery is webSearchQuery for FTS5 MATCH: words must all match, quoted
// phrases match as phrases, "-word" excludes a word and "or" between two
// terms matches either. Each term is quoted, as FTS5 reads punctuation in
// bare terms as syntax, and the tokenizer then splits it into words as it
// split the indexed text. The last word matches as a prefix unless the
// whole query is quoted.
func ftsQuery(q string) string {
	q = strings.TrimSpace(q)
	prefix := !isQuoted(q)
	var out, before []string
	or := false

	// last is the index of the last term in out when it is a word.
	last := -1

	// stop is the first stop word left out, which exclusions with no other
	// term to follow can follow instead.
	stop := ""
	for _, tok := range tokenRe.FindAllString(q, -1) {
		phrase := isQuoted(tok)
		text, not := strings.Trim(tok, `"`), false
		if !phrase {
			text = strings.ReplaceAll(text, `"`, "")
			if strings.EqualFold(text, "or") || text == "|" {
				or = true
				continue
			}
			if len(text) > 1 && strings.HasPrefix(text, "-") {
				text, not = text[1:], true
			}

			// to_tsquery drops stop words, even as a prefix, and the prefix
			// with them.
			if isStopTerm(text) {
				if stop == "" && !not {
					stop = `"` + text + `"`
				}
				last = -1
				continue
			}
		}
		if !strings.ContainsFunc(text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
			continue
		}
		term := `"` + text + `"`
		switch {
		case not && len(out) == 0:
			// FTS5's NOT takes two operands, so an exclusion waits for the
			// first term it can follow.
			before = append(before, term)
			continue
		case not:
			out = append(out, "NOT", term)
			last = -1
		default:
			if len(out) > 0 {
				op := "AND"
				if or {
					op = "OR"
				}
				out = append(out, op)
			}
			out = append(out, term)
			last = -1
			if !phrase {
				last = len(out) - 1
			}
			for _, n := range before {
				out = append(out, "NOT", n)
			}
			before = nil
		}
		or = false
	}
	if prefix && last >= 0 {
		out[last] += "*"
	}

	// FTS5 cannot match exclusions alone, as tsquery does. When stop words
	// were all they had to follow, as in "the -draft", they follow the
	// first, which matches nearly every document.
	if len(out) == 0 && len(before) > 0 && stop != "" {
		out = append(out, stop)
		for _, n := range before {
			out = append(out, "NOT", n)
		}
	}
	return strings.Join(out, " ")
}

// isQuoted reports whether s is wrapped in double quotes.
func isQuoted(s string) bool {
	return len(s) > 1 && strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`)
}

// truncate cuts s to n characters.
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// postgresStopWords are the stop words of Postgres's english text search
// configuration (snowball's english.stop), which to_tsquery drops from a
// query.
var postgresStopWords = wordSet(`i me my myself we our ours ourselves you your yours yourself yourselves
	he him his himself she her hers herself it its itself they them their theirs
	themselves what which who whom this that these those am is are was were be
	been being have has had having do does did doing a an the and but if or
	because as until while of at by for with about against between into through
	during before after above below to from up down in out on off over under
	again further then once here there when where why how all any both each few
	more most other some such no nor not only own same so than too very s t can
	will just don should now`)

func wordSet(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

// isStopTerm reports whether to_tsquery keeps nothing of an unquoted term:
// without the punctuation around it, and split at apostrophes as
// webSearchQuery splits it, its words are all stop words, as in "the," or
// "what's". Other punctuation keeps a term whole, as in "how-to".
func isStopTerm(text string) bool {
	text = strings.TrimFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	if text == "" {
		return false
	}
	for _, w := range strings.FieldsFunc(text, func(r rune) bool { return r == '\'' || r == '’' }) {
		if !postgresStopWords[w] {
			return false
		}
	}
	return true
}

// onlyStopWords is isOnlyStopWords for unquoted text: whether to_tsquery
// keeps none of its terms, as it drops stop words and punctuation. An
// exclusion is a term there, though ftsQuery leaves out one that no other
// term can follow.
func onlyStopWords(text string) bool {
	for _, w := range strings.Fields(text) {
		if ftsQuery(strings.TrimLeft(w, "-")) != "" {
			return false
		}
	}
	return true
}

// --- Result context --------------------------------------------------------

// stopWords are the words buildResultContext does not highlight: Node's
// STOP_WORDS, postgresStopWords without some of them.
var stopWords = func() map[string]bool {
	m := maps.Clone(postgresStopWords)
	for _, w := range strings.Fields(`while between to up in out on further how all more most no not own
		can will just now`) {
		delete(m, w)
	}
	return m
}()

// breakRe are the characters a context starts or ends on.
var breakRe = regexp.MustCompile("[ .,\"'\n。！？!?…]")

// contextMatcher is buildResultContext's matching for one query.
type contextMatcher struct {
	// full matches the whole query, and highlight it or its words (its
	// quoted phrases, when it has some) but stop words.
	full, highlight *regexp.Regexp
}

func newContextMatcher(query string) *contextMatcher {
	full := regexp.QuoteMeta(query)
	parts := []string{full}
	if quoted := quotedRe.FindAllStringSubmatch(query, -1); len(quoted) > 0 {
		for _, m := range quoted {
			// An empty phrase would match between every character, and a
			// blank one every space.
			if strings.TrimSpace(m[1]) != "" {
				parts = append(parts, regexp.QuoteMeta(m[1]))
			}
		}
	} else {
		for _, w := range strings.Fields(query) {
			if !stopWords[w] {
				parts = append(parts, `\b`+regexp.QuoteMeta(w)+`\b`)
			}
		}
	}
	return &contextMatcher{
		full:      regexp.MustCompile("(?i)" + full),
		highlight: regexp.MustCompile("(?i)" + strings.Join(parts, "|")),
	}
}

// snippet is up to 250 bytes of the text around the first match, preferring
// a match of the whole query, with the matches in <b>. It reads the stored
// Markdown text, where Outline reads the plain text of the content.
func (c *contextMatcher) snippet(text string) string {
	match := -1
	if loc := c.full.FindStringIndex(text); loc != nil {
		match = loc[0]
	} else if loc := c.highlight.FindStringIndex(text); loc != nil {
		match = loc[0]
	}
	start := 0
	if offset := match - 65; offset > 0 {
		if loc := breakRe.FindStringIndex(text[offset:]); loc != nil {
			start = offset + loc[0]
		}
	}

	// Ends on the last break within the window, or at the window itself
	// when the text has none.
	maxEnd := min(len(text), start+250)
	for maxEnd < len(text) && !utf8.RuneStart(text[maxEnd]) {
		maxEnd--
	}
	end := maxEnd
	for _, loc := range breakRe.FindAllStringIndex(text[start:min(len(text), maxEnd+utf8.UTFMax)], -1) {
		if i := start + loc[0]; i > start && i <= maxEnd {
			end = i
		}
	}
	return c.highlight.ReplaceAllString(text[start:end], "<b>$0</b>")
}
