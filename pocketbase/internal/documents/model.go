// Package documents ports Outline's documents.* API endpoints
// (server/routes/api/documents) and the Document model queries they rely
// on.
package documents

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

const documentsName = "documents"

// Find is Document.findByPk: id is a uuid or a "slug-urlId". Deleted
// documents are found only with withDeleted. It returns nil when there is
// no such document.
func Find(app core.App, id string, withDeleted bool) (*core.Record, error) {
	uuidID, urlID := urls.ParseID(id)
	q := app.RecordQuery(documentsName)
	switch {
	case uuidID != "":
		q.AndWhere(dbx.HashExp{"id": uuidID})
	case urlID != "":
		q.AndWhere(dbx.HashExp{"urlId": urlID})
	default:
		return nil, nil
	}
	if !withDeleted {
		q.AndWhere(dbx.HashExp{"deletedAt": ""})
	}
	rec := &core.Record{}
	if err := q.Limit(1).One(rec); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return rec, nil
}

// load is Document.findByPk with the actor's memberships followed by
// authorize(): a missing document is the authorization error Outline gives
// a null document.
func load(r *service.Request, id, action string) (*policy.Document, error) {
	rec, err := Find(r.E.App, id, false)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, api.AuthorizationError()
	}
	d, err := policy.LoadDocument(r.E.App, r.Actor, rec)
	if err != nil {
		return nil, err
	}
	if !policy.CanDocument(r.Actor, action, d) {
		return nil, api.AuthorizationError()
	}
	return d, nil
}

// published is the Document default scope's condition: published, not a
// template and not a trial import.
var published = dbx.NewExp("[[documents.publishedAt]] != '' AND [[documents.template]] = 0 AND json_extract([[documents.sourceMetadata]], '$.trial') IS NULL")

// query is a findAllWithCtx / countWithCtx: documents the actor can read
// that match where.
type query struct {
	where []dbx.Expression
	// includeDrafts drops the default scope's published condition.
	includeDrafts bool
	// withDeleted is paranoid: false, for deleted documents and documents
	// of deleted collections.
	withDeleted bool
	// order is the ORDER BY, see orderBy.
	order []string
}

func (q query) conditions(actor *policy.Actor) dbx.Expression {
	conds := append([]dbx.Expression{policy.AccessibleDocuments(actor, q.withDeleted)}, q.where...)
	if !q.includeDrafts {
		conds = append(conds, published)
	}
	if !q.withDeleted {
		conds = append(conds, dbx.HashExp{"documents.deletedAt": ""})
	}
	return dbx.And(conds...)
}

// find returns a page of the documents with the actor's memberships.
func (q query) find(r *service.Request, offset, limit int) ([]*policy.Document, error) {
	var recs []*core.Record
	err := r.E.App.RecordQuery(documentsName).AndWhere(q.conditions(r.Actor)).
		OrderBy(q.order...).Offset(int64(offset)).Limit(int64(limit)).All(&recs)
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
// (DocumentsSortParamsSchema), index aside.
var sortColumns = map[string]bool{"createdAt": true, "updatedAt": true, "publishedAt": true, "title": true, "popularityScore": true}

// readSort reads sort and direction. Direction is DESC unless ASC is sent.
func readSort(b api.Body, allowed map[string]bool, fallback string) (sort, direction string, err error) {
	sort, err = b.String("sort")
	if err != nil {
		return "", "", err
	}
	if sort == "" {
		sort = fallback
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

// orderBy is ORDER BY column direction with Postgres's NULL order: NULLs
// (stored as "") last ascending and first descending. Titles compare
// without case, closer to Postgres's collation than SQLite's bytes.
func orderBy(table, column, direction string) []string {
	col := "[[" + table + "." + column + "]]"
	switch column {
	case "title":
		return []string{col + " COLLATE NOCASE " + direction}
	case "popularityScore":
		return []string{col + " " + direction}
	}
	return []string{col + " = '' " + direction, col + " " + direction}
}

// draftVisible is draftVisibilityClauses: a draft is visible to its creator
// and to users with a membership on it.
func draftVisible(userID string) dbx.Expression {
	return dbx.Or(dbx.HashExp{"documents.createdById": userID}, policy.MembershipDocuments(userID))
}

// quoteIDs writes validated uuids as a SQL list.
func quoteIDs(ids []string) string {
	return "'" + strings.Join(ids, "','") + "'"
}

// navigationNode is a node of a collection's documentStructure.
type navigationNode struct {
	ID       string            `json:"id"`
	Children []json.RawMessage `json:"children"`
}

// structure returns the collection's documentStructure (structureFor).
func structure(c *core.Record) []json.RawMessage {
	var nodes []json.RawMessage
	_ = c.UnmarshalJSONField("documentStructure", &nodes)
	return nodes
}

// documentTree is Collection.getDocumentTree: the node of a document in
// the structure, with its children sorted like the collection, or nil.
func documentTree(c *core.Record, documentID string) json.RawMessage {
	var find func(nodes []json.RawMessage) json.RawMessage
	find = func(nodes []json.RawMessage) json.RawMessage {
		for _, raw := range nodes {
			var n navigationNode
			if json.Unmarshal(raw, &n) != nil {
				continue
			}
			if n.ID == documentID {
				return raw
			}
			if found := find(n.Children); found != nil {
				return found
			}
		}
		return nil
	}
	return find(structure(c))
}
