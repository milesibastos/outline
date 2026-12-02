// Package fileoperations ports Outline's fileOperations.* API endpoints
// (server/routes/api/fileOperations) and FileOperation.createExport, which
// collections.export and documents.export use.
package fileoperations

import (
	"encoding/json"
	"net/http"
	"path"
	"strings"

	"github.com/google/uuid"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Collection is the file operations collection.
const Collection = "file_operations"

// Audited are the collections the endpoints write with audit events. Pass
// them to events.Register once, with the app's other audited collections.
var Audited = []string{Collection}

// sortColumns maps FileOperation's attributes, which fileOperations.list
// sorts by, to their columns.
var sortColumns = map[string]string{
	"id": "id", "type": "type", "format": "format", "state": "state", "key": "key",
	"url": "url", "error": "error", "size": "size", "options": "options",
	"userId": "userId", "teamId": "teamId", "collectionId": "outlineCollectionId",
	"documentId": "documentId", "createdAt": "createdAt", "updatedAt": "updatedAt",
	"deletedAt": "deletedAt",
}

// Register binds the fileOperations.* endpoints. deps must have its
// defaults filled (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps) {
	h := &handlers{deps: deps}
	routes := []service.Route{
		{Name: "fileOperations.info", Fn: h.info},
		{Name: "fileOperations.list", Fn: h.list, Role: policy.RoleAdmin},
		{Name: "fileOperations.redirect", Fn: h.redirect, GET: true},
		{Name: "fileOperations.delete", Fn: h.delete, Role: policy.RoleAdmin},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

type handlers struct {
	deps service.Deps
}

// find is FileOperation.findByPk with rejectOnEmpty: a file operation that
// is not deleted.
func find(app core.App, id string) (*core.Record, error) {
	rec, err := records.FindByPk(app, Collection, id, false)
	if err == nil && rec == nil {
		err = api.NotFoundError()
	}
	return rec, err
}

// load finds a file operation with its source (the withSource scope) and
// authorizes the action on it.
func load(r *service.Request, id, action string) (*policy.FileOperation, error) {
	rec, err := find(r.E.App, id)
	if err != nil {
		return nil, err
	}
	ops, err := policy.LoadFileOperations(r.E.App, r.Actor, []*core.Record{rec})
	if err != nil {
		return nil, err
	}
	if !policy.CanFileOperation(r.Actor, action, ops[0]) {
		return nil, api.AuthorizationError()
	}
	return ops[0], nil
}

// --- fileOperations.info ---------------------------------------------------

func (h *handlers) info(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	op, err := load(r, id, "read")
	if err != nil {
		return err
	}
	data, err := presentAll(r.E.App, []*policy.FileOperation{op})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"data": data[0]})
}

// --- fileOperations.list ---------------------------------------------------

func (h *handlers) list(r *service.Request, b api.Body) error {
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	sort, err := b.String("sort")
	if err != nil {
		return err
	}
	if sort == "" {
		sort = "createdAt"
	}
	column, ok := sortColumns[sort]
	if !ok {
		return api.ValidationError("sort: Invalid sort parameter")
	}
	direction, err := b.String("direction")
	if err != nil {
		return err
	}
	if direction != "ASC" {
		direction = "DESC"
	}
	typ, ok, err := b.OneOf("type", "import", "export")
	if err != nil {
		return err
	}
	if !ok {
		return api.ValidationError(`type: Invalid option: expected one of "import"|"export"`)
	}
	if !policy.CanUpdateTeam(r.Actor) {
		return api.AuthorizationError()
	}

	app := r.E.App
	var recs []*core.Record
	err = listQuery(app, r.Actor, typ).
		Select(Collection + ".*").
		OrderBy(Collection + "." + column + " " + direction).
		Offset(int64(page.Offset)).
		Limit(int64(page.Limit)).
		All(&recs)
	if err != nil {
		return err
	}
	// A first page that is not full holds every operation.
	total := len(recs)
	if page.Offset > 0 || total == page.Limit {
		if err := listQuery(app, r.Actor, typ).Select("COUNT(*)").Row(&total); err != nil {
			return err
		}
	}

	ops, err := policy.LoadFileOperations(app, r.Actor, recs)
	if err != nil {
		return err
	}
	data, err := presentAll(app, ops)
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"pagination": page.Page(total),
		"data":       data,
		"policies":   policy.FileOperationPolicies(r.Actor, ops),
	})
}

// listQuery selects the team's file operations of the type, leaving out
// those on the personal collections of other users: a collection export,
// the export of a document in one, or an export whose source was personal
// when it was made.
func listQuery(app core.App, actor *policy.Actor, typ string) *dbx.SelectQuery {
	return app.RecordQuery(Collection).
		LeftJoin("collections c", dbx.NewExp("[[c.id]] = [["+Collection+".outlineCollectionId]]")).
		LeftJoin("documents d", dbx.NewExp("[[d.id]] = [["+Collection+".documentId]]")).
		LeftJoin("collections dc", dbx.NewExp("[[dc.id]] = [[d.outlineCollectionId]]")).
		AndWhere(dbx.HashExp{
			Collection + ".teamId":    actor.TeamID(),
			Collection + ".type":      typ,
			Collection + ".deletedAt": "",
		}).
		AndWhere(dbx.NewExp(
			"COALESCE([[c.ownerId]], '') IN ('', {:user}) AND "+
				"COALESCE([[dc.ownerId]], '') IN ('', {:user}) AND "+
				"COALESCE(json_extract(CASE WHEN json_valid([["+Collection+".options]]) THEN [["+Collection+".options]] END, '$.personalOwnerId'), '') IN ('', {:user})",
			dbx.Params{"user": actor.ID()},
		))
}

// --- fileOperations.redirect -----------------------------------------------

func (h *handlers) redirect(r *service.Request, b api.Body) error {
	// The body's id, or else the query string's (a GET's body is its
	// query string already).
	if !b.Set("id") {
		if q := r.E.Request.URL.Query().Get("id"); q != "" {
			raw, _ := json.Marshal(q)
			b = api.Body{"id": raw}
		}
	}
	id, err := b.OptionalUUID("id")
	if err != nil {
		return err
	}
	if id == "" {
		return api.ValidationError("id is required")
	}
	op, err := load(r, id, "read")
	if err != nil {
		return err
	}
	if op.GetString("state") != "complete" {
		return api.ValidationError("%s is not complete yet", op.GetString("type"))
	}
	url, err := h.deps.Files.SignedURL(op.GetString("key"), files.DefaultSignedURLExpires)
	if err != nil {
		return err
	}
	return r.E.Redirect(http.StatusFound, url)
}

// --- fileOperations.delete -------------------------------------------------

func (h *handlers) delete(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	// Deleting needs no source (FileOperation.unscoped()).
	rec, err := find(r.E.App, id)
	if err != nil {
		return err
	}
	if !policy.CanFileOperation(r.Actor, "delete", &policy.FileOperation{Record: rec}) {
		return api.AuthorizationError()
	}

	// FileOperation's BeforeDestroy hook removes the file first. It is
	// removed outside a transaction, so storage I/O does not hold SQLite's
	// write lock.
	if err := h.deps.Storage.Delete(rec.GetString("key")); err != nil {
		return err
	}
	rec.Set("deletedAt", types.NowDateTime())
	if err := r.E.App.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "delete"}), rec); err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// --- FileOperation.createExport --------------------------------------------

// ExportSource is what an export copies: a collection, a document, or
// the workspace when it has neither.
type ExportSource struct {
	// Name names the export's file, and the export unless it is the
	// workspace's.
	Name         string
	CollectionID string
	DocumentID   string
	// IncludeAttachments is left to the column's default when nil.
	IncludeAttachments *bool
	Options            map[string]any
}

// CreateExport is FileOperation.createExport: it saves an export of the
// source and responds with it. The export task runs from the
// fileOperations.create event, as in FileOperationCreatedProcessor.
func CreateExport(r *service.Request, format string, source ExportSource) error {
	app := r.E.App
	op, err := records.NewIn(app, Collection)
	if err != nil {
		return err
	}
	op.Load(map[string]any{
		"type":                "export",
		"state":               "creating",
		"format":              format,
		"key":                 exportKey(source.Name, r.Actor.TeamID(), format),
		"size":                0,
		"userId":              r.Actor.ID(),
		"teamId":              r.Actor.TeamID(),
		"outlineCollectionId": source.CollectionID,
		"documentId":          source.DocumentID,
	})
	if source.Options != nil {
		op.Set("options", source.Options)
	}
	if source.IncludeAttachments != nil {
		op.Set("includeAttachments", *source.IncludeAttachments)
	}
	if err := app.SaveWithContext(r.Audited(reqctx.EventOptions{}), op); err != nil {
		return err
	}

	// presentFileOperation names a workspace export after its file.
	name := source.Name
	if source.CollectionID == "" && source.DocumentID == "" {
		name = path.Base(op.GetString("key"))
	}
	return api.OK(r.E, map[string]any{
		"success": true,
		"data":    map[string]any{"fileOperation": presentOne(op, name, r.Actor.User)},
	})
}

// exportKey is FileOperation.getExportKey.
func exportKey(name, teamID, format string) string {
	// The name is one segment of the key, so a "/" in it must not add a
	// directory. SanitizeKey sanitizes the rest of it as the file name.
	fileName := strings.ReplaceAll(truncate(name, 100), "/", "") + "-export." + strings.Replace(format, "outline-", "", 1) + ".zip"
	return files.SanitizeKey("uploads/" + teamID + "/" + uuid.NewString() + "/" + fileName)
}

// truncate cuts s to at most n characters.
func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// --- presenter ---------------------------------------------------------------

// presentAll presents file operations with their users, deleted ones
// included, as the default scope loads them with paranoid: false.
func presentAll(app core.App, ops []*policy.FileOperation) ([]map[string]any, error) {
	userIDs := make([]string, len(ops))
	for i, op := range ops {
		userIDs[i] = op.GetString("userId")
	}
	users, err := present.ByID(app, "users", userIDs)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(ops))
	for i, op := range ops {
		out[i] = presentOne(op.Record, displayName(op), users[op.GetString("userId")])
	}
	return out, nil
}

// displayName is the name presentFileOperation gives an operation: its
// collection's name, its document's title, or its file's name.
func displayName(op *policy.FileOperation) string {
	if op.Collection != nil && op.Collection.GetString("name") != "" {
		return op.Collection.GetString("name")
	}
	if op.Document != nil {
		if title := op.Document.GetString("title"); title != "" {
			return title
		}
		return "Untitled"
	}
	return path.Base(op.GetString("key"))
}

// Present is presentFileOperation for an operation with its source loaded
// and its user.
func Present(op *policy.FileOperation, user *core.Record) map[string]any {
	return presentOne(op.Record, displayName(op), user)
}

// presentOne is presentFileOperation.
func presentOne(op *core.Record, name string, user *core.Record) map[string]any {
	return map[string]any{
		"id":           op.Id,
		"type":         op.GetString("type"),
		"format":       op.GetString("format"),
		"name":         name,
		"state":        op.GetString("state"),
		"error":        present.Nullable(op.GetString("error")),
		"size":         op.GetInt("size"),
		"collectionId": present.Nullable(op.GetString("outlineCollectionId")),
		"documentId":   present.Nullable(op.GetString("documentId")),
		"user":         present.User(user),
		"createdAt":    present.Time(op.GetDateTime("createdAt")),
		"updatedAt":    present.Time(op.GetDateTime("updatedAt")),
	}
}
