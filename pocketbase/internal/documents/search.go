package documents

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/filter"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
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
	// searchQueryWindow is SearchQuery.recencyWindow: a search refining the
	// previous one within it updates that record instead of adding one.
	searchQueryWindow = 30 * time.Second
)

// searchSortColumns are SortFilter's values.
var searchSortColumns = []string{"createdAt", "updatedAt", "title"}

// searchFilters is documentSearchFilter: documentId matches the document
// and its descendants (expandDocumentIdLeaves).
func searchFilters(teamID string) filter.Schema {
	s := listFilters(teamID)
	s["documentId"] = filter.Field{Kind: filter.UUID, Operators: []string{"eq", "in"}, Match: func(ids []string) dbx.Expression {
		return inValues{text: `[[documents.id]] IN (
			WITH RECURSIVE subtree(id) AS (
				SELECT d.id FROM documents d WHERE {in}
				UNION
				SELECT d.id FROM documents d JOIN subtree ON d.parentDocumentId = subtree.id WHERE d.deletedAt = ''
			)
			SELECT id FROM subtree)`, column: "d.id", values: ids}
	}}
	return s
}

// searchRequest is the body shared by the search endpoints
// (BaseSearchSchema with sort and direction).
type searchRequest struct {
	query string
	// sort and direction are "" when not sent.
	sort, direction string
	// where is the filters, or the deprecated parameters, as a condition
	// on documents (nil when there are none).
	where dbx.Expression
	page  api.Pagination
}

func readSearch(r *service.Request, b api.Body) (*searchRequest, error) {
	if b.Set("shareId") {
		// Searching a public share is served once shares are ported.
		return nil, api.InvalidRequestError("shareId is not supported yet")
	}
	s := &searchRequest{}
	var err error
	if s.query, err = b.String("query"); err != nil {
		return nil, err
	}
	if s.sort, _, err = b.OneOf("sort", searchSortColumns...); err != nil {
		return nil, err
	}
	if s.direction, _, err = b.OneOf("direction", "ASC", "DESC"); err != nil {
		return nil, err
	}
	// The snippet sizes are accepted, but the Postgres provider ignores
	// them too.
	for _, key := range []string{"snippetMinWords", "snippetMaxWords"} {
		if _, _, err := api.Get[float64](b, key); err != nil {
			return nil, err
		}
	}

	schema := searchFilters(r.Actor.TeamID())
	filters, err := readFilters(b, schema)
	if err != nil {
		return nil, err
	}
	legacy := []string{"collectionId", "userId", "documentId", "dateFilter", "statusFilter"}
	if filters != nil && slices.ContainsFunc(legacy, b.Has) {
		return nil, api.ValidationError("filters cannot be combined with deprecated parameters collectionId, userId, documentId, dateFilter, or statusFilter")
	}
	if filters == nil {
		if filters, err = legacySearchFilters(b); err != nil {
			return nil, err
		}
	}
	if s.page, err = api.Paginate(r.E, b); err != nil {
		return nil, err
	}
	if filters == nil {
		return s, nil
	}

	// authorizeFilterFields and expandDocumentIdLeaves: the actor must read
	// the collections and documents the filter names.
	if err := authorizeFilterCollections(r, filters, ""); err != nil {
		return nil, err
	}
	for _, id := range list.ToUniqueStringSlice(filter.Values(filters, "documentId")) {
		if _, err := load(r, r.E.App, id, "read", false); err != nil {
			return nil, err
		}
	}
	s.where = filter.Where(filters, schema)
	return s, nil
}

// legacySearchFilters is legacyParamsToFilter for the deprecated search
// parameters.
func legacySearchFilters(b api.Body) (*filter.Node, error) {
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
	dateFilter, _, err := b.OneOf("dateFilter", "day", "week", "month", "year")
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
	var shapes []filter.Node
	for _, s := range statusFilter {
		switch s {
		case "archived":
			shapes = append(shapes, filter.Condition("archivedAt", "isNotNull", nil))
		case "published", "draft":
			published := "isNull"
			if s == "published" {
				published = "isNotNull"
			}
			shapes = append(shapes, filter.Group("AND",
				filter.Condition("archivedAt", "isNull", nil),
				filter.Condition("publishedAt", published, nil)))
		default:
			return nil, api.ValidationError("statusFilter: Invalid option")
		}
	}
	switch len(shapes) {
	case 0:
	case 1:
		leaves = append(leaves, shapes[0])
	default:
		leaves = append(leaves, filter.Group("OR", shapes...))
	}
	return filter.Combine(leaves), nil
}

// scope is PostgresSearchProvider.buildWhere for the actor: documents they
// can read, drafts only their own or ones they are a member of, without
// templates and trial imports.
func (s *searchRequest) scope(actor *policy.Actor) query {
	q := query{includeDrafts: true, where: []dbx.Expression{listable, readable(actor.ID())}}
	if s.where != nil {
		q.where = append(q.where, s.where)
	}
	return q
}

// --- documents.search_titles -----------------------------------------------

func (h *handlers) searchTitles(r *service.Request, b api.Body) error {
	s, err := readSearch(r, b)
	if err != nil {
		return err
	}
	if strings.TrimSpace(s.query) == "" {
		return api.ValidationError("query: Invalid input")
	}
	q := s.scope(r.Actor)
	q.where = append(q.where, dbx.NewExp("instr(lower([[documents.title]]), lower({:title})) > 0", dbx.Params{"title": s.query}))
	q.order = orderBy(documentsName, cmp.Or(s.sort, "updatedAt"), cmp.Or(s.direction, "DESC"))
	docs, err := q.find(r, s.page.Offset, s.page.Limit)
	if err != nil {
		return err
	}
	return respondList(r, docs, s.page.Info())
}

// --- documents.search ------------------------------------------------------

func (h *handlers) search(r *service.Request, b api.Body) error {
	startedAt := time.Now()
	s, err := readSearch(r, b)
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
	presented, err := r.Present.Documents(r.Ctx, docs, present.DocumentOptions{})
	if err != nil {
		return err
	}
	data := make([]any, len(results))
	for i, res := range results {
		item := map[string]any{"document": presented[i]}
		if s.query != "" {
			item["ranking"] = res.ranking
			item["context"] = searchContext(res.doc.GetString("text"), s.query)
		}
		data[i] = item
	}

	// Later pages of the same search are not recorded again.
	if s.query != "" && s.page.Offset == 0 {
		if err := recordSearchQuery(r, s.query, total, time.Since(startedAt)); err != nil {
			r.E.App.Logger().Warn("Failed to record search query", "error", err)
		}
	}
	return api.OK(r.E, map[string]any{
		"pagination": s.page.Page(total),
		"data":       data,
		"policies":   policy.DocumentPolicies(r.Actor, docs),
	})
}

// searchResult is a document found by a search, with its ranking.
type searchResult struct {
	doc     *policy.Document
	ranking float64
}

// ranked is PostgresSearchProvider.rankedSearch: a page of the documents
// matching the query, best first, and how many match. A query that matches
// nothing is tried again as a phrase, which matches it as literal text.
func (s *searchRequest) ranked(r *service.Request) ([]searchResult, int, error) {
	text := parseQuery(s.query)
	results, total, err := s.run(r, text)
	if err != nil || len(results) > 0 || s.query == "" || strings.Contains(s.query, `"`) {
		return results, total, err
	}
	// URLs already match as literal text, so only the remaining text is
	// quoted.
	rest := strings.Join(strings.Fields(removeURLs(s.query, text.urls)), " ")
	rest = strings.TrimSpace(truncate(rest, maxQueryLength-2))
	// An empty page past the first can still follow earlier matches.
	if utf8.RuneCountInString(rest) < 2 || total > 0 {
		return results, total, nil
	}
	return s.run(r, parseQuery(strings.Join(append([]string{`"` + rest + `"`}, text.urls...), " ")))
}

// run is runRankedSearch and countResults.
func (s *searchRequest) run(r *service.Request, text textQuery) ([]searchResult, int, error) {
	app := r.E.App
	// The parentheses keep dbx from quoting the constant as a column.
	ranking := "(0)"
	conds := []dbx.Expression{s.scope(r.Actor).conditions(r.Actor)}
	// search ranks the documents matching the query's terms. Its columns
	// are named apart from the documents' ones, which filters use
	// unqualified.
	var join func(q *dbx.SelectQuery) *dbx.SelectQuery
	if s.query != "" {
		if text.match != "" {
			typ := "LEFT JOIN"
			if text.fullText {
				typ = "JOIN"
			}
			join = func(q *dbx.SelectQuery) *dbx.SelectQuery {
				return q.Join(typ, `(
					SELECT m.id AS searchId, -bm25(_documents_fts, 10.0, 2.0, 1.0) AS searchRank
					FROM _documents_fts JOIN _documents_search_ids m ON m.rid = _documents_fts.rowid
					WHERE _documents_fts MATCH {:match}
				) search`, dbx.NewExp("search.searchId = [[documents.id]]", dbx.Params{"match": text.match}))
			}
			// bm25 is negative and lower is better, so its negation ranks
			// like ts_rank, with the popularity boost.
			ranking = "coalesce(search.searchRank * (1 + 0.25 * ln(1 + max(documents.popularityScore, 0))), 0)"
		} else if text.fullText {
			// No term to match, as to_tsquery gives for punctuation alone.
			conds = append(conds, dbx.NewExp("0"))
		}
		for i, phrase := range text.contains {
			p := "contains" + strconv.Itoa(i)
			conds = append(conds, dbx.NewExp(
				"(instr(lower([[documents.title]]), lower({:"+p+"})) > 0 OR instr(lower([[documents.text]]), lower({:"+p+"})) > 0)",
				dbx.Params{p: phrase}))
		}
	}
	from := func(cols ...string) *dbx.SelectQuery {
		q := app.DB().Select(cols...).From(documentsName).Where(dbx.And(conds...))
		if join != nil {
			q = join(q)
		}
		return q
	}

	var order []string
	if s.query != "" && s.sort == "" {
		order = []string{"ranking DESC", "[[documents.updatedAt]] DESC"}
	} else {
		sort, direction := cmp.Or(s.sort, "updatedAt"), cmp.Or(s.direction, "DESC")
		order = orderBy(documentsName, sort, direction)
		if s.query != "" {
			order = append(order, "ranking DESC")
		}
	}
	var rows []struct {
		ID      string  `db:"id"`
		Ranking float64 `db:"ranking"`
	}
	err := from("documents.id AS id", ranking+" AS ranking").OrderBy(order...).
		Offset(int64(s.page.Offset)).Limit(int64(s.page.Limit)).All(&rows)
	if err != nil {
		return nil, 0, searchError(err)
	}

	// The total is known without counting unless the page was full, or
	// empty past the first.
	total := s.page.Offset + len(rows)
	if len(rows) == s.page.Limit || (s.page.Offset > 0 && len(rows) == 0) {
		if err := from("count(*)").Row(&total); err != nil {
			return nil, 0, searchError(err)
		}
	}
	if len(rows) == 0 {
		return nil, total, nil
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
	return results, total, nil
}

// searchError is the validation error Outline gives a query the full-text
// parser refuses. Queries are quoted term by term, so this is a safety net.
func searchError(err error) error {
	if strings.Contains(err.Error(), "fts5: syntax error") {
		return api.ValidationError("Invalid search query")
	}
	return err
}

// recordSearchQuery is SearchQuery.record: a search that refines the
// actor's previous one, made from the same source within the recency
// window, updates it.
func recordSearchQuery(r *service.Request, query string, results int, took time.Duration) error {
	app := r.E.App
	source := "app"
	if a, ok := reqctx.ActorFrom(r.Ctx); ok && a.AuthType != "" {
		source = a.AuthType
	}
	query = truncate(query, searchQueryLength)
	since := time.Now().UTC().Add(-searchQueryWindow).Format("2006-01-02 15:04:05.000Z")
	var rec *core.Record
	var existing []*core.Record
	err := app.RecordQuery("search_queries").
		AndWhere(dbx.HashExp{"teamId": r.Actor.TeamID(), "userId": r.Actor.ID(), "shareId": "", "source": source}).
		AndWhere(dbx.NewExp("[[createdAt]] >= {:since}", dbx.Params{"since": since})).
		OrderBy("[[createdAt]] DESC").Limit(1).All(&existing)
	if err != nil {
		return err
	}
	if len(existing) > 0 {
		prev := existing[0].GetString("query")
		if strings.HasPrefix(query, prev) || strings.HasPrefix(prev, query) {
			rec = existing[0]
		}
	}
	if rec == nil {
		if rec, err = records.NewIn(app, "search_queries"); err != nil {
			return err
		}
		rec.Set("teamId", r.Actor.TeamID())
		rec.Set("userId", r.Actor.ID())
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

func parseQuery(query string) textQuery {
	q := truncate(query, maxQueryLength)
	t := textQuery{match: ftsQuery(q), urls: urlRe.FindAllString(q, -1)}
	rest := removeURLs(q, t.urls)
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
	prefix := !(len(q) > 1 && strings.HasPrefix(q, `"`) && strings.HasSuffix(q, `"`))
	var out, before []string
	or := false
	// last is the index of the last term in out when it is a word.
	last := -1
	for _, tok := range tokenRe.FindAllString(q, -1) {
		phrase := len(tok) > 1 && strings.HasPrefix(tok, `"`) && strings.HasSuffix(tok, `"`)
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
		default:
			if len(out) > 0 && or {
				out = append(out, "OR")
			} else if len(out) > 0 {
				out = append(out, "AND")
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
		if not {
			last = -1
		}
	}
	if prefix && last >= 0 {
		out[last] += "*"
	}
	return strings.Join(out, " ")
}

// truncate cuts s to n characters.
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// --- Result context --------------------------------------------------------

// stopWords are Postgres's English stop words, which are not highlighted.
var stopWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`i me my myself we our ours ourselves you your yours yourself
		yourselves he him his himself she her hers herself it its itself they
		them their theirs themselves what which who whom this that these
		those am is are was were be been being have has had having do does
		did doing a an the and but if or because as until of at by for with
		about against into through during before after above below from down
		off over under again then once here there when where why any both
		each few other some such nor only same so than too very s t don
		should`) {
		m[w] = true
	}
	return m
}()

// breakRe are the characters a context starts or ends on.
var breakRe = regexp.MustCompile("[ .,\"'\n。！？!?…]")

// searchContext is buildResultContext: up to 250 bytes of the text around
// the first match of the query, preferring a match of the whole query, with
// the matches in <b>. It reads the stored Markdown text, where Outline
// reads the plain text of the content.
func searchContext(text, query string) string {
	full := "(?i)" + regexp.QuoteMeta(query)
	parts := []string{regexp.QuoteMeta(query)}
	if quoted := quotedRe.FindAllStringSubmatch(query, -1); len(quoted) > 0 {
		for _, m := range quoted {
			parts = append(parts, regexp.QuoteMeta(m[1]))
		}
	} else {
		for _, w := range strings.Fields(query) {
			if !stopWords[w] {
				parts = append(parts, `\b`+regexp.QuoteMeta(w)+`\b`)
			}
		}
	}
	highlight := regexp.MustCompile("(?i)" + strings.Join(parts, "|"))

	match := -1
	if loc := regexp.MustCompile(full).FindStringIndex(text); loc != nil {
		match = loc[0]
	} else if loc := highlight.FindStringIndex(text); loc != nil {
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
	return highlight.ReplaceAllString(text[start:end], "<b>$0</b>")
}
