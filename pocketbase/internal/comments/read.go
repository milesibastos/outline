package comments

import (
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

func (h *handlers) info(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	includeAnchorText, err := b.Bool("includeAnchorText", false)
	if err != nil {
		return err
	}
	c, err := findComment(r.E.App, id)
	if err != nil {
		return err
	}
	d, _, err := authorizeComment(r, r.E.App, c, "read", "read")
	if err != nil {
		return err
	}
	var anchors map[string]string
	if includeAnchorText {
		docs := map[string]*core.Record{d.Id: d.Record}
		if anchors, err = h.anchorTexts(r, []*core.Record{c}, docs); err != nil {
			return err
		}
	}
	return respond(r, []*core.Record{c}, anchors, nil)
}

// statusFilters are CommentStatusFilter's values and their conditions.
var statusFilters = map[string]dbx.Expression{
	"resolved":   dbx.NewExp("[[comments.resolvedById]] != ''"),
	"unresolved": dbx.HashExp{"comments.resolvedById": ""},
}

// list is comments.list (Comment.findAllWithCtx): the comments of a
// document, of a collection's documents, or of every published document the
// actor can read.
func (h *handlers) list(r *service.Request, b api.Body) error {
	sort := "createdAt"
	if b.Set("sort") {
		s, _, err := b.OneOf("sort", "createdAt", "updatedAt")
		if err != nil {
			return api.ValidationError("sort: Invalid input")
		}
		sort = s
	}
	direction, err := b.String("direction")
	if err != nil {
		return err
	}
	if direction != "ASC" {
		direction = "DESC"
	}
	documentID, err := b.String("documentId")
	if err != nil {
		return err
	}
	collectionID, err := b.String("collectionId")
	if err != nil {
		return err
	}
	parentID, err := b.OptionalUUID("parentCommentId")
	if err != nil {
		return err
	}
	statuses, _, err := api.Get[[]string](b, "statusFilter")
	if err != nil {
		return err
	}
	includeAnchorText, err := b.Bool("includeAnchorText", false)
	if err != nil {
		return err
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	if !policy.CanListComments(r.Actor) {
		return api.AuthorizationError()
	}

	app := r.E.App
	var doc *policy.Document
	where := []dbx.Expression{dbx.HashExp{"comments.deletedAt": ""}}
	if documentID != "" {
		if doc, err = loadDocument(r, app, documentID, "read"); err != nil {
			return err
		}
		where = append(where, dbx.HashExp{"comments.documentId": doc.Id})
	} else {
		// Without a document the join keeps the comments on published
		// documents the actor can read, in the collection when one is given.
		join := []dbx.Expression{
			dbx.NewExp("[[documents.id]] = [[comments.documentId]]"),
			dbx.HashExp{"documents.deletedAt": "", "documents.template": false},
			dbx.NewExp("[[documents.publishedAt]] != ''"),
			dbx.NewExp("json_extract([[documents.sourceMetadata]], '$.trial') IS NULL"),
			policy.AccessibleDocuments(r.Actor, false),
		}
		if collectionID != "" {
			c, err := records.FindByPk(app, "collections", collectionID, false)
			if err != nil {
				return err
			}
			if c == nil {
				return api.AuthorizationError()
			}
			loaded, err := policy.LoadCollection(app, r.Actor, c)
			if err != nil {
				return err
			}
			if !policy.CanCollection(r.Actor, "readDocument", loaded) {
				return api.AuthorizationError()
			}
			join = append(join, dbx.HashExp{"documents.outlineCollectionId": c.Id})
		}
		where = append(where, existsDocument{dbx.And(join...)})
	}
	if parentID != "" {
		where = append(where, dbx.HashExp{"comments.parentCommentId": parentID})
	}
	var statusConds []dbx.Expression
	for _, s := range statuses {
		cond, ok := statusFilters[s]
		if !ok {
			return api.ValidationError("statusFilter: Invalid option")
		}
		statusConds = append(statusConds, cond)
	}
	if len(statusConds) > 0 {
		where = append(where, dbx.Or(statusConds...))
	}

	var comments []*core.Record
	err = app.RecordQuery(commentsName).AndWhere(dbx.And(where...)).
		OrderBy("[[comments." + sort + "]] " + direction).
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).All(&comments)
	if err != nil {
		return err
	}
	var total int
	err = app.DB().Select("count(*)").From(commentsName).AndWhere(dbx.And(where...)).Row(&total)
	if err != nil {
		return err
	}

	var anchors map[string]string
	if includeAnchorText {
		docs := map[string]*core.Record{}
		if doc != nil {
			docs[doc.Id] = doc.Record
		} else {
			ids := make([]string, len(comments))
			for i, c := range comments {
				ids[i] = c.GetString("documentId")
			}
			if docs, err = present.ByID(app, "documents", ids); err != nil {
				return err
			}
		}
		if anchors, err = h.anchorTexts(r, comments, docs); err != nil {
			return err
		}
	}
	return respond(r, comments, anchors, page.Page(total))
}

// existsDocument is EXISTS (SELECT 1 FROM documents WHERE where), the
// inner join Outline makes without loading document columns.
type existsDocument struct{ where dbx.Expression }

// Build builds the EXISTS condition with its subquery.
func (e existsDocument) Build(db *dbx.DB, params dbx.Params) string {
	return "EXISTS (SELECT 1 FROM {{documents}} WHERE " + e.where.Build(db, params) + ")"
}
