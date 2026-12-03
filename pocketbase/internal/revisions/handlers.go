package revisions

import (
	"slices"
	"time"
	"unicode/utf8"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Register adds the revisions.* endpoints.
func Register(app core.App, deps service.Deps) {
	h := &handlers{deps: deps}
	routes := []service.Route{
		{Name: "revisions.info", Fn: h.info},
		{Name: "revisions.update", Fn: h.update},
		{Name: "revisions.delete", Fn: h.delete, Role: policy.RoleAdmin},
		{Name: "revisions.list", Fn: h.list},
		{Name: "revisions.export", Fn: h.export, Limit: &service.Limit{Requests: 25, Window: time.Minute}},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

// maxNameLength is RevisionValidation.maxNameLength.
const maxNameLength = 255

type handlers struct {
	deps service.Deps
}

// findRevision is Revision.findByPk with rejectOnEmpty.
func findRevision(app core.App, id string) (*core.Record, error) {
	rev, err := FindByID(app, id)
	if err == nil && rev == nil {
		err = api.NotFoundError()
	}
	return rev, err
}

func respond(r *service.Request, rev *core.Record) error {
	data, err := r.Present.Revisions(r.Ctx, []*core.Record{rev}, true)
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"data":     data[0],
		"policies": policy.RevisionPolicies(r.Actor, []*core.Record{rev}),
	})
}

// --- revisions.info --------------------------------------------------------

// info returns a revision, or with documentId the document as it is now,
// presented as a revision under a stable id.
func (h *handlers) info(r *service.Request, b api.Body) error {
	id, err := b.OptionalUUID("id")
	if err != nil {
		return err
	}
	documentID, err := b.OptionalUUID("documentId")
	if err != nil {
		return err
	}
	app := r.E.App
	var rev *core.Record
	switch {
	case id != "":
		if rev, err = findRevision(app, id); err != nil {
			return err
		}
		if _, err := documents.Load(r, app, rev.GetString("documentId"), "listRevisions", false); err != nil {
			return err
		}
	case documentID != "":
		d, err := documents.Load(r, app, documentID, "listRevisions", false)
		if err != nil {
			return err
		}
		if rev, err = BuildFromDocument(app, d.Record); err != nil {
			return err
		}
		rev.Id = LatestID(d.Id)
	default:
		return api.ValidationError("id or documentId is required")
	}
	return respond(r, rev)
}

// --- revisions.update ------------------------------------------------------

// update names a revision, or clears its name with null.
func (h *handlers) update(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	if !b.Has("name") {
		return api.ValidationError("name: Required")
	}

	// null clears the name, which is stored as "".
	name, set, err := api.Get[string](b, "name")
	if err != nil {
		return err
	}
	if set && (name == "" || utf8.RuneCountInString(name) > maxNameLength) {
		return api.ValidationError("name: must be between 1 and %d characters", maxNameLength)
	}

	// The revision is read and saved in one transaction: a save writes every
	// column, so a revision read before a concurrent revisions.delete would
	// otherwise be written back undeleted, with its title and content.
	var rev *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		var err error
		if rev, err = findRevision(tx, id); err != nil {
			return err
		}

		// The revision check needs no query, so it runs before the document's.
		if !policy.CanRevision(r.Actor, "update", rev) {
			return api.AuthorizationError()
		}
		if _, err := documents.Load(r, tx, rev.GetString("documentId"), "update", false); err != nil {
			return err
		}

		// Like revision.save() in Node, renaming writes no event.
		rev.Set("name", name)
		return tx.SaveWithContext(reqctx.WithoutEvent(r.Ctx), rev)
	})
	if err != nil {
		return err
	}
	return respond(r, rev)
}

// --- revisions.delete ------------------------------------------------------

// delete soft deletes a revision, see Delete.
func (h *handlers) delete(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		rev, err := findRevision(tx, id)
		if err != nil {
			return err
		}
		if _, err := documents.Load(r, tx, rev.GetString("documentId"), "read", false); err != nil {
			return err
		}
		if !policy.CanRevision(r.Actor, "delete", rev) {
			return api.AuthorizationError()
		}
		return Delete(r.Audited(reqctx.EventOptions{Name: "delete"}), tx, h.deps.Events, rev)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// --- revisions.list --------------------------------------------------------

// listColumns are the columns a listed revision is read with: all but its
// content and markdown, which can be large.
var listColumns = []string{
	"id", "title", "createdAt", "updatedAt", "userId", "documentId", "editorVersion",
	"version", "icon", "color", "name", "deletedAt", "collaboratorIds", "sourceMetadata",
}

// notNull are the columns a revision always has a value in.
var notNull = []string{"id", "title", "createdAt", "updatedAt", "userId", "documentId", "version", "collaboratorIds"}

// orderBy sorts by column with Postgres's NULL order, NULLs last ascending
// and first descending, as PocketBase stores NULL as "".
func orderBy(column, direction string) []string {
	col := "[[" + column + "]]"
	if slices.Contains(notNull, column) {
		return []string{col + " " + direction}
	}
	return []string{"(" + col + " = '' OR " + col + " IS NULL) " + direction, col + " " + direction}
}

// sortable reports whether the list can be sorted by the column: any
// Revision attribute.
func sortable(column string) bool {
	return column == "content" || column == "text" || slices.Contains(listColumns, column)
}

// LoadHistory loads the document whose revisions the actor lists. The
// history of a deleted document is listed only to those who could restore
// it.
func LoadHistory(r *service.Request, app core.App, documentID string) (*policy.Document, error) {
	d, err := documents.Load(r, app, documentID, "listRevisions", true)
	if err != nil {
		return nil, err
	}
	if d.IsDeleted() && !policy.CanDocument(r.Actor, "restore", d) {
		return nil, api.AuthorizationError()
	}
	return d, nil
}

// list returns a document's revisions, deleted ones included, without their
// content.
func (h *handlers) list(r *service.Request, b api.Body) error {
	documentID, err := b.UUID("documentId")
	if err != nil {
		return err
	}
	// Like prefault("createdAt"), only a missing sort takes the default: null
	// and "" are refused.
	sort := "createdAt"
	if b.Has("sort") {
		if sort, err = b.Required("sort"); err != nil {
			return err
		}
	}
	if !sortable(sort) {
		return api.ValidationError("sort: Invalid sort parameter")
	}
	direction, err := b.String("direction")
	if err != nil {
		return err
	}
	if direction != "ASC" {
		direction = "DESC"
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}

	app := r.E.App
	d, err := LoadHistory(r, app, documentID)
	if err != nil {
		return err
	}

	var revs []*core.Record
	err = app.RecordQuery(Collection).
		Select(listColumns...).
		Where(dbx.HashExp{"documentId": d.Id}).
		OrderBy(orderBy(sort, direction)...).
		Offset(int64(page.Offset)).
		Limit(int64(page.Limit)).
		All(&revs)
	if err != nil {
		return err
	}
	data, err := r.Present.Revisions(r.Ctx, revs, false)
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"pagination": page.Info(),
		"data":       data,
		"policies":   policy.RevisionPolicies(r.Actor, revs),
	})
}

// --- revisions.export ------------------------------------------------------

// export returns a revision as markdown, or as a file in the format the
// Accept header asks for. The document must not be deleted, and the actor
// may list its revisions and download it.
func (h *handlers) export(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	rev, err := findRevision(r.E.App, id)
	if err != nil {
		return err
	}

	// Document.findByPk with rejectOnEmpty: unlike documents.Load, a
	// missing document (deleted, or a template) is not found.
	rec, err := documents.Find(r.E.App, rev.GetString("documentId"), false)
	if err != nil {
		return err
	}
	if rec == nil || rec.GetBool("template") {
		return api.NotFoundError()
	}
	docs, err := policy.LoadDocuments(r.E.App, r.Actor, []*core.Record{rec}, false)
	if err != nil {
		return err
	}
	if !policy.CanDocument(r.Actor, "listRevisions", docs[0]) || !policy.CanDocument(r.Actor, "download", docs[0]) {
		return api.AuthorizationError()
	}
	return documents.ExportRevision(r, h.deps, rec, rev)
}
