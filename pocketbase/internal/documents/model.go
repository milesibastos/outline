// Package documents ports Outline's documents.* API endpoints
// (server/routes/api/documents) and the Document model queries they rely
// on.
package documents

import (
	"context"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

const documentsName = "documents"

// Find is Document.findByPk, see records.FindByPk.
func Find(app core.App, id string, withDeleted bool) (*core.Record, error) {
	return records.FindByPk(app, documentsName, id, withDeleted)
}

// CommentCount is Document.commentCount: the comments of unresolved
// threads. Resolving a thread resolves its replies too.
func CommentCount(app core.App, documentID string) (int64, error) {
	return app.CountRecords("comments", dbx.HashExp{"documentId": documentID, "deletedAt": "", "resolvedAt": ""})
}

// summaryOf is Document.getSummary for a document whose content is data:
// its summary, or else the first line of its plain text with a version,
// the second without one, as Outline does.
func summaryOf(ctx context.Context, conv content.Converter, d *core.Record, data content.Data) (string, error) {
	if summary := d.GetString("summary"); summary != "" {
		return summary, nil
	}
	text, err := conv.ProsemirrorToPlainText(ctx, data)
	if err != nil {
		return "", err
	}
	want := 1
	if d.GetInt("version") != 0 {
		want = 0
	}
	for line := range strings.SplitSeq(text, "\n") {
		if line == "" {
			continue
		}
		if want == 0 {
			return line, nil
		}
		want--
	}
	return "", nil
}

// Load is Document.findByPk with the actor's memberships followed by
// authorize(): a missing document is the authorization error Outline gives
// a null document. Deleted documents are found only with withDeleted, and
// templates never, as findByPk looks for template: false.
func Load(r *service.Request, app core.App, id, action string, withDeleted bool) (*policy.Document, error) {
	rec, err := Find(app, id, withDeleted)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.GetBool("template") {
		return nil, api.AuthorizationError()
	}
	docs, err := policy.LoadDocuments(app, r.Actor, []*core.Record{rec}, withDeleted)
	if err != nil {
		return nil, err
	}
	if !policy.CanDocument(r.Actor, action, docs[0]) {
		return nil, api.AuthorizationError()
	}
	return docs[0], nil
}

var (
	isPublished = dbx.NewExp("[[documents.publishedAt]] != ''")
	notArchived = dbx.HashExp{"documents.archivedAt": ""}

	// notTemplate leaves out templates, which are not Documents in
	// Outline, even with drafts.
	notTemplate = dbx.NewExp("[[documents.template]] = 0")

	// listable leaves out templates and trial imports.
	listable = dbx.And(notTemplate, dbx.NewExp("json_extract([[documents.sourceMetadata]], '$.trial') IS NULL"))

	// published is the Document default scope (publishedWhere).
	published = dbx.And(isPublished, listable)
)

// isTrialImport is Document.isTrialImport: a document imported during a
// trial, which documents.info refuses with a payment required error.
func isTrialImport(d *core.Record) bool {
	if d.GetString("importId") == "" {
		return false
	}
	var meta map[string]any
	_ = d.UnmarshalJSONField("sourceMetadata", &meta)
	switch v := meta["trial"].(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v != ""
	}
	return true
}

// query is a findAllWithCtx / countWithCtx: documents the actor can read
// that match where.
type query struct {
	where []dbx.Expression

	// includeDrafts drops the default scope's published and trial
	// conditions, and shows drafts only to their creator and members
	// (policy.VisibleDrafts), unless access is set. Templates stay out.
	includeDrafts bool

	// withDeleted is paranoid: false, for deleted documents and documents
	// of deleted collections.
	withDeleted bool

	// order is the ORDER BY, see orderBy.
	order []string

	// access is which documents the query may see: by default those the
	// actor can access, else such as a team's for a search of a public
	// share that was authorized before (searchForTeam). It replaces all of
	// withAccess, the draft rule of includeDrafts too, so where must leave
	// out the drafts the actor may not see.
	access dbx.Expression
}

func (q query) conditions(actor *policy.Actor) dbx.Expression {
	access := q.access
	if access == nil {
		// Document.withAccess.
		access = policy.AccessibleDocuments(actor, q.withDeleted)
		if q.includeDrafts {
			access = dbx.And(access, policy.VisibleDrafts(actor.ID()))
		}
	}
	conds := append([]dbx.Expression{access}, q.where...)
	if q.includeDrafts {
		conds = append(conds, notTemplate)
	} else {
		conds = append(conds, published)
	}
	if !q.withDeleted {
		conds = append(conds, dbx.HashExp{"documents.deletedAt": ""})
	}
	return dbx.And(conds...)
}

// FindAllByIDs is Document.findAllWithCtx({ where: { id: ids },
// includeDrafts }): the live documents among ids that the actor can read,
// in no particular order.
func FindAllByIDs(r *service.Request, ids []string, includeDrafts bool) ([]*policy.Document, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	q := query{where: []dbx.Expression{dbx.In("documents.id", list.ToInterfaceSlice(ids)...)}, includeDrafts: includeDrafts}
	return q.find(r, 0, -1)
}

// find returns a page of the documents with the actor's memberships.
func (q query) find(r *service.Request, offset, limit int) ([]*policy.Document, error) {
	return q.findContext(context.Background(), r, offset, limit)
}

// findContext is find with a query that stops when ctx is done.
func (q query) findContext(ctx context.Context, r *service.Request, offset, limit int) ([]*policy.Document, error) {
	var recs []*core.Record
	err := r.E.App.RecordQuery(documentsName).AndWhere(q.conditions(r.Actor)).
		OrderBy(q.order...).Offset(int64(offset)).Limit(int64(limit)).WithContext(ctx).All(&recs)
	if err != nil {
		return nil, err
	}
	return policy.LoadDocuments(r.E.App, r.Actor, recs, q.withDeleted)
}

func (q query) count(r *service.Request) (int, error) {
	var total int
	err := r.E.App.DB().Select("count(*)").From(documentsName).Where(q.conditions(r.Actor)).Row(&total)
	return total, err
}

// sortColumns are the columns documents can be sorted by
// (DocumentsSortParamsSchema), and listSortColumns adds the collection's
// structure order (index), which only documents.list implements.
var (
	sortColumns     = map[string]bool{"createdAt": true, "updatedAt": true, "publishedAt": true, "title": true, "popularityScore": true}
	listSortColumns = map[string]bool{"createdAt": true, "updatedAt": true, "publishedAt": true, "title": true, "popularityScore": true, "index": true}
)

// readSort reads sort, updatedAt by default, and direction, DESC unless
// ASC is sent.
func readSort(b api.Body, allowed map[string]bool) (sort, direction string, err error) {
	sort, err = b.String("sort")
	if err != nil {
		return "", "", err
	}
	if sort == "" {
		sort = "updatedAt"
	}
	if !allowed[sort] {
		return "", "", api.ValidationError("sort: Invalid input")
	}
	direction, err = b.String("direction")
	if direction != "ASC" {
		direction = "DESC"
	}
	return sort, direction, err
}

// nullable are the sort columns that hold NULL (stored as "").
var nullable = map[string]bool{"publishedAt": true, "archivedAt": true, "deletedAt": true}

// orderBy is ORDER BY column direction with Postgres's NULL order: NULLs
// last ascending and first descending. Titles compare without case, closer
// to Postgres's collation than SQLite's bytes. Columns that are never NULL
// order plainly, so their indexes serve the sort.
func orderBy(table, column, direction string) []string {
	col := "[[" + table + "." + column + "]]"
	switch {
	case column == "title":
		return []string{col + " COLLATE NOCASE " + direction}
	case nullable[column]:
		return []string{col + " = '' " + direction, col + " " + direction}
	}
	return []string{col + " " + direction}
}

// inValues is an expression whose text holds "{in}", each replaced by
// "column IN (values)" with the values bound as parameters.
type inValues struct {
	text, column string
	values       []string
	params       dbx.Params
}

func (e inValues) Build(db *dbx.DB, params dbx.Params) string {
	in := dbx.In(e.column, list.ToInterfaceSlice(e.values)...).Build(db, params)
	return dbx.NewExp(strings.ReplaceAll(e.text, "{in}", in), e.params).Build(db, params)
}
