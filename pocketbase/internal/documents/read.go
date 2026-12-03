package documents

import (
	"slices"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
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
			return inValues{text: "EXISTS (SELECT 1 FROM json_each([[documents.collaboratorIds]]) o WHERE {in})", column: "o.value", values: ids}
		}},
		"ownerIds": {Kind: filter.UUID, Operators: eqIn, Match: func(ids []string) dbx.Expression {
			return inValues{text: `(EXISTS (SELECT 1 FROM json_each([[documents.ownerIds]]) o WHERE {in})
				OR [[documents.outlineCollectionId]] IN (
					SELECT c.id FROM collections c, json_each(c.ownerIds) o
					WHERE c.teamId = {:ownerTeam} AND {in}
				))`, column: "o.value", values: ids, params: dbx.Params{"ownerTeam": teamID}}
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

// readCollectionScope reads an optional collectionId the actor must read
// the documents of, as a condition on documents (nil when not sent).
func readCollectionScope(r *service.Request, b api.Body) (dbx.Expression, error) {
	id, err := b.OptionalUUID("collectionId")
	if err != nil || id == "" {
		return nil, err
	}
	if _, err := collections.Load(r, r.E.App, id, "readDocument", false); err != nil {
		return nil, err
	}
	return dbx.HashExp{"documents.outlineCollectionId": id}, nil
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
	sort, direction, err := readSort(b, listSortColumns)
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
	backlinkID, err := b.OptionalUUID("backlinkDocumentId")
	if err != nil {
		return err
	}
	legacyParentID, err := b.OptionalUUID("parentDocumentId")
	if err != nil {
		return err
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
	schema := listFilters(r.Actor.TeamID())
	filters, err := readFilters(b, schema)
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

	// A member of the parent document may not have access to its collection,
	// so the legacy collectionId filter is dropped for them.
	parentID := legacyParentID
	if parentID == "" {
		parentID = filter.TopLevelEq(filters, "parentDocumentId")
	}
	if parentID != "" && legacyCollectionID != "" {
		member, err := isMember(r.E.App, parentID, userID)
		if err != nil {
			return err
		}
		if member {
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

	var q query
	if !statusSet && !filter.HasField(filters, "archivedAt") {
		q.where = append(q.where, notArchived)
	}

	// Sorting by index follows the collection's structure, so it is only
	// meaningful for one collection: the page is taken from the structure.
	var (
		indexed  string
		indexIDs []string
		indexLen int
	)
	if collectionID := filter.TopLevelEq(filters, "collectionId"); collectionID != "" && sort == "index" {
		c, err := collections.Load(r, r.E.App, collectionID, "readDocument", false)
		if err != nil {
			return err
		}
		indexed = c.Id
		nodes := Structure(c.Record)
		indexLen = len(nodes)
		if direction == "DESC" {
			slices.Reverse(nodes)
		}

		// One extra id lets client requests tell there is a next page.
		for _, n := range nodes[min(page.Offset, len(nodes)):min(page.Offset+page.Limit+1, len(nodes))] {
			indexIDs = append(indexIDs, n.ID)
		}
		q.where = append(q.where, dbx.In("documents.id", list.ToInterfaceSlice(indexIDs)...))
	} else if sort != "index" {
		// Documents have no index column: without one collection's structure
		// to follow, the index sort leaves the order to the database, as
		// Outline does.
		q.order = orderBy(documentsName, sort, direction)
	}

	if filters != nil {
		if err := authorizeFilterCollections(r, filters, indexed); err != nil {
			return err
		}
		exp, err := filter.Where(filters, schema)
		if err != nil {
			return err
		}
		q.where = append(q.where, exp)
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
		q.where = append(q.where, readable(userID))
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
		q.where = append(q.where, listable)
	}

	docs, pagination, err := api.PageQuery(r.E, page, func(offset, limit int) ([]*policy.Document, error) {
		if indexed == "" {
			return q.find(r, offset, limit)
		}

		// The page was cut from the structure, so fetch all of its ids and
		// keep the first limit of them in structure order: a LIMIT without
		// that order would drop arbitrary documents.
		docs, err := q.find(r, 0, len(indexIDs))
		if err != nil {
			return nil, err
		}
		sortByIDs(docs, indexIDs)
		return docs[:min(limit, len(docs))], nil
	}, func() (int, error) {
		if indexed != "" {
			return indexLen, nil
		}
		return q.count(r)
	})
	if err != nil {
		return err
	}
	return respondList(r, docs, pagination)
}

// isMember reports whether the user is a member of the document, directly
// or through a group.
func isMember(app core.App, documentID, userID string) (bool, error) {
	var ids []string
	err := app.DB().Select("documents.id").From(documentsName).
		Where(dbx.HashExp{"documents.id": documentID}).AndWhere(policy.MembershipDocuments(userID)).
		Limit(1).Column(&ids)
	return len(ids) > 0, err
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
// the documents of every collection the filter names, but the one already
// authorized.
func authorizeFilterCollections(r *service.Request, filters *filter.Node, authorized string) error {
	ids := slices.DeleteFunc(filter.Values(filters, "collectionId"), func(id string) bool { return id == authorized })
	if len(ids) == 0 {
		return nil
	}
	recs, err := r.E.App.FindRecordsByIds("collections", ids, func(q *dbx.SelectQuery) error {
		q.AndWhere(dbx.HashExp{"deletedAt": ""})
		return nil
	})
	if err != nil {
		return err
	}
	loaded, err := policy.LoadCollections(r.E.App, r.Actor, recs)
	if err != nil {
		return err
	}
	if len(loaded) < len(list.ToUniqueStringSlice(ids)) {
		return api.AuthorizationError()
	}
	for _, c := range loaded {
		if !policy.CanCollection(r.Actor, "readDocument", c) {
			return api.AuthorizationError()
		}
	}
	return nil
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

// listPage responds with a page of q, sorted as the body asks (by the
// sort columns), without a total. inCollection limits it to the body's
// collectionId, when sent.
func listPage(r *service.Request, b api.Body, q query, inCollection bool) error {
	return filteredPage(r, b, q, inCollection, nil)
}

// filteredPage is listPage with the body's filters, read against s (none
// when nil) after the sort as the schema orders them. They become
// conditions after the request is validated, as Postgres checks their
// dates when the query runs.
func filteredPage(r *service.Request, b api.Body, q query, inCollection bool, s filter.Schema) error {
	sort, direction, err := readSort(b, sortColumns)
	if err != nil {
		return err
	}
	var filters *filter.Node
	if s != nil {
		if filters, err = readFilters(b, s); err != nil {
			return err
		}
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	if inCollection {
		scope, err := readCollectionScope(r, b)
		if err != nil {
			return err
		}
		if scope != nil {
			q.where = append(q.where, scope)
		}
	}
	if filters != nil {
		exp, err := filter.Where(filters, s)
		if err != nil {
			return err
		}
		q.where = append(q.where, exp)
	}
	q.order = orderBy(documentsName, sort, direction)
	docs, err := q.find(r, page.Offset, page.Limit)
	if err != nil {
		return err
	}
	return respondList(r, docs, page.Info())
}

func (h *handlers) archived(r *service.Request, b api.Body) error {
	if sort, _ := b.String("sort"); sort == "index" {
		return api.ValidationError("Sorting archived documents by index is not supported")
	}
	q := query{where: []dbx.Expression{dbx.NewExp("[[documents.archivedAt]] != ''")}}
	return listPage(r, b, q, true)
}

// trash is the user's trash: the deleted documents they can read, drafts
// only their own or ones they are a member of.
func trash(userID string) query {
	return query{
		where:         []dbx.Expression{dbx.NewExp("[[documents.deletedAt]] != ''"), readable(userID)},
		includeDrafts: true,
		withDeleted:   true,
	}
}

func (h *handlers) deleted(r *service.Request, b api.Body) error {
	return filteredPage(r, b, trash(r.Actor.ID()), false, deletedFilters)
}

func (h *handlers) viewed(r *service.Request, b api.Body) error {
	sort, direction, err := readSort(b, map[string]bool{"updatedAt": true, "createdAt": true})
	if err != nil {
		return err
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	app := r.E.App

	// View.findAccessibleIds: the actor's views of documents they can read,
	// drafts only when they created them or are members.
	visible := query{where: []dbx.Expression{readable(r.Actor.ID())}, includeDrafts: true}
	var recs []*core.Record
	err = app.RecordQuery(documentsName).
		InnerJoin("views", dbx.NewExp("[[views.documentId]] = [[documents.id]]")).
		Where(dbx.HashExp{"views.userId": r.Actor.ID()}).AndWhere(visible.conditions(r.Actor)).
		OrderBy("[[views." + sort + "]] " + direction).
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).All(&recs)
	if err != nil {
		return err
	}
	docs, err := policy.LoadDocuments(app, r.Actor, recs, false)
	if err != nil {
		return err
	}
	return respondList(r, docs, page.Info())
}

// dateFilters are DURATION_BY_DATE_FILTER.
var dateFilters = map[string]string{"day": "-P1D", "week": "-P1W", "month": "-P1M", "year": "-P1Y"}

// readDateFilter reads DateFilterSchema's dateFilter, an optional union of
// literals: only a missing key is no filter, and zod refuses any other
// value, null and "" included, with "Invalid input".
func readDateFilter(b api.Body) (string, error) {
	if !b.Has("dateFilter") {
		return "", nil
	}
	v, _, err := api.Get[string](b, "dateFilter")
	if _, ok := dateFilters[v]; err != nil || !ok {
		return "", api.ValidationError("dateFilter: Invalid input")
	}
	return v, nil
}

func (h *handlers) drafts(r *service.Request, b api.Body) error {
	dateFilter, err := readDateFilter(b)
	if err != nil {
		return err
	}
	q := query{
		where:         []dbx.Expression{dbx.HashExp{"documents.createdById": r.Actor.ID(), "documents.publishedAt": ""}},
		includeDrafts: true,
	}
	if dateFilter != "" {
		since, _ := types.ParseDateTime(filter.FromDuration(time.Now().UTC(), dateFilters[dateFilter]))
		q.where = append(q.where, dbx.NewExp("[[documents.updatedAt]] >= {:since}", dbx.Params{"since": since.String()}))
	}
	return listPage(r, b, q, true)
}

// --- documents.info, insights, users and documents -------------------------

func (h *handlers) info(r *service.Request, b api.Body) error {
	if b.Set("shareId") {
		return h.shareInfo(r, b)
	}

	// A null id fails zodIdType().optional() before the refine runs.
	if !b.Has("id") {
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

	// The body is validated before a caller who is not signed in is
	// refused, as the validate middleware runs before the handler.
	if r.Actor == nil {
		return api.AuthenticationError("Authentication required")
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
	if isTrialImport(rec) {
		return api.PaymentRequiredError()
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
	if v := r.Present.APIVersion; v != 0 {
		return v, nil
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
	d, err := Load(r, r.E.App, id, "listViews", false)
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
		if t, err := types.ParseDateTime(v); err == nil && !t.IsZero() {
			return t.Time(), nil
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
	userID, err := b.OptionalUUID("userId")
	if err != nil {
		return err
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	d, err := Load(r, r.E.App, id, "read", false)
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
			WHERE gp.deletedAt = '' AND (gp.documentId = {:doc} OR (gp.outlineCollectionId = {:col} AND {:col} != ''))
		)`, dbx.Params{"doc": d.Id, "col": d.GetString("outlineCollectionId")}),
	)
	if d.Collection != nil && d.Collection.GetString("permission") != "" {
		members = dbx.Or(members, dbx.NewExp("[[users.role]] != {:guest}", dbx.Params{"guest": policy.RoleGuest}))
	}
	where := dbx.And(dbx.HashExp{"users.teamId": d.GetString("teamId"), "users.suspendedAt": "", "users.deletedAt": ""}, members)
	if query != "" {
		where = dbx.And(where, api.UnaccentContains("users.name", query))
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
	d, err := Load(r, r.E.App, id, "read", false)
	if err != nil {
		return err
	}

	// Node answers { data: undefined }, which JSON leaves out.
	body := map[string]any{}
	if d.Collection != nil {
		if tree := documentTree(d.Collection.Record, d.Id); tree != nil {
			body["data"] = tree
		}
	}
	return api.OK(r.E, body)
}

// documentTree is Collection.getDocumentTree: the document's node in the
// collection's documentStructure, with its children sorted as the
// collection sorts, or nil when the document is not in it, as a draft is
// not.
func documentTree(c *core.Record, id string) *Node {
	node := findNode(Structure(c), id)
	if node == nil {
		return nil
	}
	var sort struct {
		Field     string `json:"field"`
		Direction string `json:"direction"`
	}
	_ = c.UnmarshalJSONField("sort", &sort)
	return sortTree(node, sort.Field, sort.Direction)
}

// sortTree is sortNavigationNodes for a node's children: kept in index
// order, or naturally sorted by title at every level.
func sortTree(n *Node, field, direction string) *Node {
	if field != "title" {
		return n
	}
	var walk func(nodes []Node)
	walk = func(nodes []Node) {
		slices.SortStableFunc(nodes, func(a, b Node) int {
			c := natural.Compare(a.Title, b.Title)
			if direction == "desc" {
				c = -c
			}
			return c
		})
		for i := range nodes {
			walk(nodes[i].Children)
		}
	}
	walk(n.Children)
	return n
}
