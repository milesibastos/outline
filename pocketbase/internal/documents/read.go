package documents

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/filter"
	"github.com/milesibastos/outline/pocketbase/internal/natural"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// statuses are StatusFilter's values.
var statuses = []string{"published", "draft", "archived"}

// listFilters is documentListFilter for the actor's team: collectionId and
// documentId name other columns, userId matches collaborators and ownerIds
// the owners of the document or of its collection.
func listFilters(teamID string) filter.Schema {
	eqIn := []string{"eq", "in"}
	return filter.Schema{
		"createdAt":    {Kind: filter.Date},
		"updatedAt":    {Kind: filter.Date},
		"publishedAt":  {Kind: filter.Date},
		"archivedAt":   {Kind: filter.Date},
		"title":        {Kind: filter.String},
		"templateId":   {Kind: filter.UUID},
		"collectionId": {Kind: filter.UUID, Column: "outlineCollectionId"},
		"createdById":  {Kind: filter.UUID, Operators: eqIn},
		"userId": {Kind: filter.UUID, Operators: eqIn, Match: func(ids []string) dbx.Expression {
			return dbx.NewExp("EXISTS (SELECT 1 FROM json_each([[documents.collaboratorIds]]) WHERE value IN (" + quoteIDs(ids) + "))")
		}},
		"ownerIds": {Kind: filter.UUID, Operators: eqIn, Match: func(ids []string) dbx.Expression {
			list := quoteIDs(ids)
			return dbx.NewExp(`(EXISTS (SELECT 1 FROM json_each([[documents.ownerIds]]) WHERE value IN (`+list+`))
				OR [[documents.outlineCollectionId]] IN (
					SELECT c.id FROM collections c, json_each(c.ownerIds) o
					WHERE c.teamId = {:ownerTeam} AND o.value IN (`+list+`)
				))`, dbx.Params{"ownerTeam": teamID})
		}},
		"documentId":       {Kind: filter.UUID, Column: "id"},
		"parentDocumentId": {Kind: filter.UUID},
	}
}

// deletedFilters is documentsDeletedFilter.
var deletedFilters = filter.Schema{
	"deletedAt":   {Kind: filter.Date},
	"deletedById": {Kind: filter.UUID},
}

// readFilters reads the "filters" list, or nil when it was not sent.
func readFilters(b api.Body, s filter.Schema) (*filter.Node, error) {
	if !b.Has("filters") {
		return nil, nil
	}
	nodes, err := filter.Parse(b["filters"], s)
	if err != nil {
		return nil, err
	}
	return filter.Combine(nodes), nil
}

// readCollectionID reads an optional collection uuid.
func readCollectionID(b api.Body) (string, error) {
	if !b.Set("collectionId") {
		return "", nil
	}
	return b.UUID("collectionId")
}

// authorizeCollection is Collection.findByPk followed by authorize(): the
// actor must read the collection's documents.
func authorizeCollection(r *service.Request, id string) (*policy.Collection, error) {
	rec, err := collections.Find(r.E.App, id, false)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, api.AuthorizationError()
	}
	c, err := policy.LoadCollection(r.E.App, r.Actor, rec)
	if err != nil {
		return nil, err
	}
	if !policy.CanCollection(r.Actor, "readDocument", c) {
		return nil, api.AuthorizationError()
	}
	return c, nil
}

// respondList presents a page of documents with their policies.
func respondList(r *service.Request, docs []*policy.Document, pagination map[string]any) error {
	data, err := r.Present.Documents(r.Ctx, docs, present.DocumentOptions{})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"pagination": pagination,
		"data":       data,
		"policies":   policy.DocumentPolicies(r.Actor, docs),
	})
}

// --- documents.list --------------------------------------------------------

func (h *handlers) list(r *service.Request, b api.Body) error {
	sort, direction, err := readSort(b, withIndex(sortColumns), "updatedAt")
	if err != nil {
		return err
	}
	// user and collection are the legacy aliases of userId and collectionId.
	legacyUserID, err := firstUUID(b, "userId", "user")
	if err != nil {
		return err
	}
	legacyCollectionID, err := firstUUID(b, "collectionId", "collection")
	if err != nil {
		return err
	}
	backlinkID := ""
	if b.Set("backlinkDocumentId") {
		if backlinkID, err = b.UUID("backlinkDocumentId"); err != nil {
			return err
		}
	}
	legacyParentID := ""
	if b.Set("parentDocumentId") {
		if legacyParentID, err = b.UUID("parentDocumentId"); err != nil {
			return err
		}
	}
	statusFilter, statusSet, err := api.Get[[]string](b, "statusFilter")
	if err != nil {
		return err
	}
	for _, s := range statusFilter {
		if !slices.Contains(statuses, s) {
			return api.ValidationError("statusFilter: Invalid option")
		}
	}
	userID := r.Actor.ID()
	filters, err := readFilters(b, listFilters(r.Actor.TeamID()))
	if err != nil {
		return err
	}
	if filters != nil && (legacyUserID != "" || legacyCollectionID != "" || b.Has("parentDocumentId") || b.Has("statusFilter")) {
		return api.ValidationError("filters cannot be combined with deprecated parameters userId, collectionId, parentDocumentId, or statusFilter")
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	app := r.E.App

	// A member of the parent document may not have access to its collection,
	// so the legacy collectionId filter is dropped for them.
	parentID := legacyParentID
	if parentID == "" {
		parentID = filter.TopLevelEq(filters, "parentDocumentId")
	}
	if parentID != "" && legacyCollectionID != "" {
		var n int
		err := app.DB().Select("count(*)").From(documentsName).
			Where(dbx.HashExp{"documents.id": parentID}).AndWhere(policy.MembershipDocuments(userID)).Row(&n)
		if err != nil {
			return err
		}
		if n > 0 {
			legacyCollectionID = ""
		}
	}

	if filters == nil {
		var leaves []filter.Node
		if legacyUserID != "" {
			leaves = append(leaves, filter.Condition("userId", "eq", legacyUserID))
		}
		if legacyCollectionID != "" {
			leaves = append(leaves, filter.Condition("collectionId", "eq", legacyCollectionID))
		}
		if b.IsNull("parentDocumentId") {
			leaves = append(leaves, filter.Condition("parentDocumentId", "isNull", nil))
		} else if legacyParentID != "" {
			leaves = append(leaves, filter.Condition("parentDocumentId", "eq", legacyParentID))
		}
		filters = filter.Combine(leaves)
	}

	q := query{order: orderBy(documentsName, sort, direction)}
	if !statusSet && !filter.HasField(filters, "archivedAt") {
		q.where = append(q.where, dbx.HashExp{"documents.archivedAt": ""})
	}

	// Sorting by index follows the collection's structure, so it is only
	// meaningful for one collection.
	var (
		loaded     []*policy.Collection
		indexIDs   []string
		indexTotal = -1
	)
	if collectionID := filter.TopLevelEq(filters, "collectionId"); collectionID != "" && sort == "index" {
		c, err := authorizeCollection(r, collectionID)
		if err != nil {
			return err
		}
		loaded = append(loaded, c)
		nodes := structure(c.Record)
		indexTotal = len(nodes)
		if direction == "DESC" {
			slices.Reverse(nodes)
		}
		// One extra id lets client requests tell there is a next page.
		for _, raw := range nodes[min(page.Offset, len(nodes)):min(page.Offset+page.Limit+1, len(nodes))] {
			var n navigationNode
			_ = json.Unmarshal(raw, &n)
			indexIDs = append(indexIDs, n.ID)
		}
		q.where = append(q.where, dbx.In("documents.id", toAny(indexIDs)...))
	}

	if filters != nil {
		if err := authorizeFilterCollections(r, filters, loaded); err != nil {
			return err
		}
		q.where = append(q.where, filter.Where(filters, listFilters(r.Actor.TeamID())))
	}
	if backlinkID != "" {
		q.where = append(q.where, dbx.NewExp(`[[documents.id]] IN (
			SELECT reverseDocumentId FROM relationships WHERE documentId = {:backlink} AND type = 'backlink'
		)`, dbx.Params{"backlink": backlinkID}))
	}

	// A filter on publishedAt can list drafts, which only their creator and
	// members may see.
	filterIncludesDrafts := !statusSet && filter.HasField(filters, "publishedAt")
	if filterIncludesDrafts {
		q.where = append(q.where, dbx.Or(dbx.NewExp("[[documents.publishedAt]] != ''"), draftVisible(userID)))
	}
	if statusSet {
		var shapes []dbx.Expression
		if slices.Contains(statusFilter, "published") {
			shapes = append(shapes, dbx.NewExp("[[documents.publishedAt]] != '' AND [[documents.archivedAt]] = ''"))
		}
		if slices.Contains(statusFilter, "draft") {
			shapes = append(shapes, dbx.And(dbx.NewExp("[[documents.publishedAt]] = '' AND [[documents.archivedAt]] = ''"), draftVisible(userID)))
		}
		if slices.Contains(statusFilter, "archived") {
			shapes = append(shapes, dbx.NewExp("[[documents.archivedAt]] != ''"))
		}
		if len(shapes) > 0 {
			q.where = append(q.where, dbx.Or(shapes...))
		}
	}
	q.includeDrafts = slices.Contains(statusFilter, "draft") || filterIncludesDrafts
	if q.includeDrafts {
		// Templates and trial imports never appear in this listing.
		q.where = append(q.where, dbx.NewExp("[[documents.template]] = 0 AND json_extract([[documents.sourceMetadata]], '$.trial') IS NULL"))
	}

	if sort == "index" {
		// The page was taken from the structure, so the query is not offset.
		q.order = nil
		docs, pagination, err := api.PageQuery(r.E, page, func(_, limit int) ([]*policy.Document, error) {
			docs, err := q.find(r, 0, limit)
			sortByIDs(docs, indexIDs)
			return docs, err
		}, func() (int, error) {
			if indexTotal >= 0 {
				return indexTotal, nil
			}
			return q.count(r)
		})
		if err != nil {
			return err
		}
		return respondList(r, docs, pagination)
	}
	docs, pagination, err := api.PageQuery(r.E, page, func(offset, limit int) ([]*policy.Document, error) {
		return q.find(r, offset, limit)
	}, func() (int, error) { return q.count(r) })
	if err != nil {
		return err
	}
	return respondList(r, docs, pagination)
}

// withIndex adds index to the sort columns.
func withIndex(cols map[string]bool) map[string]bool {
	out := map[string]bool{"index": true}
	for k, v := range cols {
		out[k] = v
	}
	return out
}

// firstUUID reads the first of keys that is set as a uuid.
func firstUUID(b api.Body, keys ...string) (string, error) {
	for _, k := range keys {
		if b.Set(k) {
			return b.UUID(k)
		}
	}
	return "", nil
}

// authorizeFilterCollections is authorizeFilterFields: the actor must read
// the documents of every collection the filter names.
func authorizeFilterCollections(r *service.Request, filters *filter.Node, loaded []*policy.Collection) error {
	for _, id := range filter.Values(filters, "collectionId") {
		if slices.ContainsFunc(loaded, func(c *policy.Collection) bool { return c.Id == id }) {
			continue
		}
		c, err := authorizeCollection(r, id)
		if err != nil {
			return err
		}
		loaded = append(loaded, c)
	}
	return nil
}

func toAny(ids []string) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// sortByIDs orders documents like ids.
func sortByIDs(docs []*policy.Document, ids []string) {
	pos := make(map[string]int, len(ids))
	for i, id := range ids {
		pos[id] = i
	}
	slices.SortFunc(docs, func(a, b *policy.Document) int { return pos[a.Id] - pos[b.Id] })
}

// --- documents.archived, deleted, viewed and drafts ------------------------

func (h *handlers) archived(r *service.Request, b api.Body) error {
	sort, direction, err := readSort(b, withIndex(sortColumns), "updatedAt")
	if err != nil {
		return err
	}
	if sort == "index" {
		return api.ValidationError("Sorting archived documents by index is not supported")
	}
	collectionID, err := readCollectionID(b)
	if err != nil {
		return err
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	q := query{where: []dbx.Expression{dbx.NewExp("[[documents.archivedAt]] != ''")}, order: orderBy(documentsName, sort, direction)}
	if collectionID != "" {
		if _, err := authorizeCollection(r, collectionID); err != nil {
			return err
		}
		q.where = append(q.where, dbx.HashExp{"documents.outlineCollectionId": collectionID})
	}
	docs, err := q.find(r, page.Offset, page.Limit)
	if err != nil {
		return err
	}
	return respondList(r, docs, page.Info())
}

func (h *handlers) deleted(r *service.Request, b api.Body) error {
	sort, direction, err := readSort(b, withIndex(sortColumns), "updatedAt")
	if err != nil {
		return err
	}
	filters, err := readFilters(b, deletedFilters)
	if err != nil {
		return err
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	q := query{
		where: []dbx.Expression{
			dbx.NewExp("[[documents.deletedAt]] != ''"),
			dbx.Or(dbx.NewExp("[[documents.publishedAt]] != ''"), draftVisible(r.Actor.ID())),
		},
		includeDrafts: true,
		withDeleted:   true,
		order:         orderBy(documentsName, sort, direction),
	}
	if filters != nil {
		q.where = append(q.where, filter.Where(filters, deletedFilters))
	}
	docs, err := q.find(r, page.Offset, page.Limit)
	if err != nil {
		return err
	}
	return respondList(r, docs, page.Info())
}

func (h *handlers) viewed(r *service.Request, b api.Body) error {
	sort, direction, err := readSort(b, map[string]bool{"updatedAt": true, "createdAt": true}, "updatedAt")
	if err != nil {
		return err
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	app := r.E.App
	userID := r.Actor.ID()

	// View.findAccessibleIds: the actor's views of documents they can read,
	// drafts only when they created them or are members.
	visible := dbx.And(
		policy.AccessibleDocuments(r.Actor, false),
		dbx.HashExp{"documents.deletedAt": ""},
		dbx.Or(dbx.NewExp("[[documents.publishedAt]] != ''"), draftVisible(userID)),
	)
	var docIDs []string
	err = app.DB().Select("views.documentId").From("views").
		InnerJoin(documentsName, dbx.NewExp("[[documents.id]] = [[views.documentId]]")).
		Where(dbx.HashExp{"views.userId": userID}).AndWhere(visible).
		OrderBy("[[views." + sort + "]] " + direction).
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).Column(&docIDs)
	if err != nil {
		return err
	}
	var docs []*policy.Document
	if len(docIDs) > 0 {
		recs, err := app.FindRecordsByIds(documentsName, docIDs)
		if err != nil {
			return err
		}
		if docs, err = policy.LoadDocuments(app, r.Actor, recs, false); err != nil {
			return err
		}
		sortByIDs(docs, docIDs)
	}
	return respondList(r, docs, page.Info())
}

// dateFilters are DURATION_BY_DATE_FILTER.
var dateFilters = map[string]string{"day": "-P1D", "week": "-P1W", "month": "-P1M", "year": "-P1Y"}

func (h *handlers) drafts(r *service.Request, b api.Body) error {
	sort, direction, err := readSort(b, withIndex(sortColumns), "updatedAt")
	if err != nil {
		return err
	}
	dateFilter, _, err := b.OneOf("dateFilter", "day", "week", "month", "year")
	if err != nil {
		return err
	}
	collectionID, err := readCollectionID(b)
	if err != nil {
		return err
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	q := query{
		where:         []dbx.Expression{dbx.HashExp{"documents.createdById": r.Actor.ID(), "documents.publishedAt": ""}},
		includeDrafts: true,
		order:         orderBy(documentsName, sort, direction),
	}
	if collectionID != "" {
		if _, err := authorizeCollection(r, collectionID); err != nil {
			return err
		}
		q.where = append(q.where, dbx.HashExp{"documents.outlineCollectionId": collectionID})
	}
	if dateFilter != "" {
		since, _ := types.ParseDateTime(filter.FromDuration(time.Now().UTC(), dateFilters[dateFilter]))
		q.where = append(q.where, dbx.NewExp("[[documents.updatedAt]] >= {:since}", dbx.Params{"since": since.String()}))
	}
	docs, err := q.find(r, page.Offset, page.Limit)
	if err != nil {
		return err
	}
	return respondList(r, docs, page.Info())
}

// --- documents.info, insights, users and documents -------------------------

func (h *handlers) info(r *service.Request, b api.Body) error {
	if b.Set("shareId") {
		// Public shares are served by the shares endpoints once they are
		// ported.
		return api.InvalidRequestError("shareId is not supported yet")
	}
	if !b.Set("id") {
		return api.ValidationError("one of id or shareId is required")
	}
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	apiVersion, err := infoAPIVersion(r, b)
	if err != nil {
		return err
	}

	// documentLoader: a deleted document is only sent to who can restore it.
	rec, err := Find(r.E.App, id, true)
	if err != nil {
		return err
	}
	if rec == nil {
		return api.NotFoundError()
	}
	docs, err := policy.LoadDocuments(r.E.App, r.Actor, []*core.Record{rec}, true)
	if err != nil {
		return err
	}
	action := "read"
	if docs[0].IsDeleted() {
		action = "restore"
	}
	if !policy.CanDocument(r.Actor, action, docs[0]) {
		return api.AuthorizationError()
	}
	data, err := r.Present.Document(r.Ctx, docs[0], present.DocumentOptions{})
	if err != nil {
		return err
	}
	var body any = data
	if apiVersion >= 2 {
		body = map[string]any{"document": data}
	}
	return api.OK(r.E, map[string]any{
		"data":     body,
		"policies": policy.DocumentPolicies(r.Actor, docs),
	})
}

// infoAPIVersion is getAPIVersion: the x-api-version header, else the
// deprecated apiVersion body key.
func infoAPIVersion(r *service.Request, b api.Body) (int, error) {
	if h := r.E.Request.Header.Get("x-api-version"); h != "" {
		return present.APIVersion(h), nil
	}
	v, _, err := api.Get[float64](b, "apiVersion")
	return int(v), err
}

func (h *handlers) insights(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	end, err := readDate(b, "endDate", time.Now().UTC())
	if err != nil {
		return err
	}
	start, err := readDate(b, "startDate", end.Add(-30*24*time.Hour))
	if err != nil {
		return err
	}
	if b.Set("startDate") && b.Set("endDate") && start.After(end) {
		return api.ValidationError("startDate must be on or before endDate")
	}
	d, err := load(r, id, "listViews")
	if err != nil {
		return err
	}
	if !d.GetBool("insightsEnabled") {
		return api.ValidationError("Insights are not enabled for this document")
	}
	var insights []*core.Record
	err = r.E.App.RecordQuery("document_insights").
		AndWhere(dbx.HashExp{"documentId": d.Id}).
		AndWhere(dbx.Between("substr([[date]], 1, 10)", start.Format(time.DateOnly), end.Format(time.DateOnly))).
		OrderBy("[[date]] ASC").All(&insights)
	if err != nil {
		return err
	}
	data := make([]any, len(insights))
	for i, in := range insights {
		data[i] = map[string]any{
			"date":          in.GetDateTime("date").Time().Format(time.DateOnly),
			"period":        in.GetString("period"),
			"viewCount":     in.GetInt("viewCount"),
			"viewerCount":   in.GetInt("viewerCount"),
			"commentCount":  in.GetInt("commentCount"),
			"reactionCount": in.GetInt("reactionCount"),
			"revisionCount": in.GetInt("revisionCount"),
			"editorCount":   in.GetInt("editorCount"),
		}
	}
	return api.OK(r.E, map[string]any{"data": data})
}

// readDate reads a date (z.coerce.date()), or fallback when it is not set.
func readDate(b api.Body, key string, fallback time.Time) (time.Time, error) {
	raw, ok, err := api.Get[any](b, key)
	if err != nil || !ok {
		return fallback, err
	}
	switch v := raw.(type) {
	case string:
		for _, layout := range []string{time.RFC3339Nano, time.DateOnly, time.DateTime} {
			if t, err := time.Parse(layout, v); err == nil {
				return t.UTC(), nil
			}
		}
	case float64:
		return time.UnixMilli(int64(v)).UTC(), nil
	}
	return time.Time{}, api.ValidationError("%s: Invalid input: expected date, received Date", key)
}

func (h *handlers) users(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	query, err := b.String("query")
	if err != nil {
		return err
	}
	userID := ""
	if b.Set("userId") {
		if userID, err = b.UUID("userId"); err != nil {
			return err
		}
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	d, err := load(r, id, "read")
	if err != nil {
		return err
	}
	if !policy.CanListUsers(r.Actor) {
		return api.AuthorizationError()
	}

	// The document's and its collection's members, and every non-guest of
	// the team when the collection is open to the workspace.
	members := dbx.Or(
		dbx.NewExp(`[[users.id]] IN (
			SELECT userId FROM user_permissions WHERE documentId = {:doc} OR (outlineCollectionId = {:col} AND {:col} != '')
			UNION
			SELECT gu.userId FROM group_permissions gp
			JOIN groups g ON g.id = gp.groupId AND g.deletedAt = ''
			JOIN group_users gu ON gu.groupId = gp.groupId
			WHERE gp.documentId = {:doc} OR (gp.outlineCollectionId = {:col} AND {:col} != '')
		)`, dbx.Params{"doc": d.Id, "col": d.GetString("outlineCollectionId")}),
	)
	if d.Collection != nil && d.Collection.GetString("permission") != "" {
		members = dbx.Or(members, dbx.NewExp("[[users.role]] != {:guest}", dbx.Params{"guest": policy.RoleGuest}))
	}
	where := dbx.And(dbx.HashExp{"users.teamId": d.GetString("teamId"), "users.suspendedAt": ""}, members)
	if query != "" {
		where = dbx.And(where, dbx.Like("users.name", query))
	}
	if userID != "" {
		where = dbx.And(where, dbx.HashExp{"users.id": userID})
	}
	app := r.E.App
	users, pagination, err := api.PageQuery(r.E, page, func(offset, limit int) ([]*core.Record, error) {
		var users []*core.Record
		err := app.RecordQuery("users").AndWhere(where).OrderBy("[[users.createdAt]] ASC").
			Offset(int64(offset)).Limit(int64(limit)).All(&users)
		return users, err
	}, func() (int, error) {
		var n int
		err := app.DB().Select("count(*)").From("users").Where(where).Row(&n)
		return n, err
	})
	if err != nil {
		return err
	}
	data := make([]any, len(users))
	for i, u := range users {
		data[i] = present.User(u)
	}
	return api.OK(r.E, map[string]any{
		"pagination": pagination,
		"data":       data,
		"policies":   policy.UserPolicies(r.Actor, users),
	})
}

func (h *handlers) documents(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	d, err := load(r, id, "read")
	if err != nil {
		return err
	}
	var tree any
	if d.Collection != nil {
		var sort struct {
			Field     string `json:"field"`
			Direction string `json:"direction"`
		}
		_ = d.Collection.UnmarshalJSONField("sort", &sort)
		if node := documentTree(d.Collection.Record, d.Id); node != nil {
			tree = sortTree(node, sort.Field, sort.Direction)
		}
	}
	return api.OK(r.E, map[string]any{"data": tree})
}

// sortTree is sortNavigationNodes for a node's children: kept in index
// order, or naturally sorted by another field at every level.
func sortTree(node json.RawMessage, field, direction string) any {
	var n map[string]any
	if json.Unmarshal(node, &n) != nil {
		return nil
	}
	if field == "index" || field == "" {
		return n
	}
	var walk func(nodes []any) []any
	walk = func(nodes []any) []any {
		out := slices.Clone(nodes)
		slices.SortStableFunc(out, func(a, b any) int {
			x, _ := a.(map[string]any)[field].(string)
			y, _ := b.(map[string]any)[field].(string)
			c := natural.Compare(x, y)
			if direction == "desc" {
				c = -c
			}
			return c
		})
		for _, child := range out {
			if m, ok := child.(map[string]any); ok {
				children, _ := m["children"].([]any)
				m["children"] = walk(children)
			}
		}
		return out
	}
	children, _ := n["children"].([]any)
	n["children"] = walk(children)
	return n
}
