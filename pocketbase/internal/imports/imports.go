// Package imports ports Outline's imports.* API endpoints
// (server/routes/api/imports) and the Import model's rules: a workspace
// runs one import at a time.
package imports

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Collection and TasksCollection are the imports and import_tasks
// collections. Imports are audited with the collections the
// collections.* endpoints write (collections.Audited).
const (
	Collection      = "imports"
	TasksCollection = "import_tasks"
)

// Services that import an uploaded file, and the one that imports from a
// connected integration (ImportableIntegrationService). Slab and Notion are
// plugins in Outline, whose import schemas are registered even when the
// plugin is not configured.
var (
	FileServices        = []string{"markdown", "okf", "json", "slab"}
	IntegrationServices = []string{"notion"}
	Services            = slices.Concat(IntegrationServices, FileServices)
)

// maxNameLength is ImportValidation.maxNameLength.
const maxNameLength = 100

// pageTypes are PageType in plugins/notion/shared/types.ts, the type a
// Notion import's input item may name.
var pageTypes = []string{"page", "database"}

// Register binds the imports.* endpoints, and the Import model's name
// validators and its check that a workspace has no other import in
// progress, which every import created goes through (collections.import
// too). deps must have its defaults filled (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps) {
	app.OnRecordCreate(Collection).BindFunc(func(e *core.RecordEvent) error {
		// Sequelize runs the validators before the BeforeCreate hook.
		if err := validateName(e.Record); err != nil {
			return err
		}
		return checkInProgress(e)
	})
	app.OnRecordUpdate(Collection).BindFunc(func(e *core.RecordEvent) error {
		// Sequelize validates a changed name on every save.
		if e.Record.GetString("name") != e.Record.Original().GetString("name") {
			if err := validateName(e.Record); err != nil {
				return err
			}
		}
		return e.Next()
	})
	routes := []service.Route{
		{Name: "imports.create", Fn: create, Role: policy.RoleAdmin, Limit: &service.Limit{Requests: 25, Window: time.Minute}},
		{Name: "imports.list", Fn: listImports, Role: policy.RoleAdmin},
		{Name: "imports.info", Fn: info, Role: policy.RoleAdmin},
		{Name: "imports.delete", Fn: remove, Role: policy.RoleAdmin},
		{Name: "imports.cancel", Fn: cancel, Role: policy.RoleAdmin},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

// validateName is the Import model's validators of name: Length and
// NotContainsUrl.
func validateName(imp *core.Record) error {
	name := imp.GetString("name")
	if utf8.RuneCountInString(name) > maxNameLength {
		return api.ValidationError("name must be %d characters or less", maxNameLength)
	}
	if urls.ContainsURL(name) {
		return api.ValidationError("Must not contain a URL")
	}
	return nil
}

// checkInProgress is Import.checkInProgress: an import is not created
// while another of its workspace is running. It runs in the create's
// transaction, and SQLite has one writer, so two creates cannot both pass,
// where Outline takes an advisory lock. A create that is not in a
// transaction yet (imports not audited by events.Register) gets one here.
func checkInProgress(e *core.RecordEvent) error {
	if !e.App.IsTransactional() {
		original := e.App
		defer func() { e.App = original }()
		return original.RunInTransaction(func(tx core.App) error {
			e.App = tx
			return checkInProgress(e)
		})
	}
	n, err := e.App.CountRecords(Collection, dbx.HashExp{
		"teamId":    e.Record.GetString("teamId"),
		"state":     list.ToInterfaceSlice(policy.ImportActiveStates),
		"deletedAt": "",
	})
	if err != nil {
		return err
	}
	if n > 0 {
		return api.UnprocessableEntityError("An import is already in progress")
	}
	return e.Next()
}

// find is Import.findByPk with rejectOnEmpty: an import that is not
// deleted.
func find(app core.App, id string) (*core.Record, error) {
	rec, err := records.FindByPk(app, Collection, id, false)
	if err == nil && rec == nil {
		err = api.NotFoundError()
	}
	return rec, err
}

// load finds an import and authorizes the action on it.
func load(r *service.Request, app core.App, id, action string) (*core.Record, error) {
	rec, err := find(app, id)
	if err != nil {
		return nil, err
	}
	if !policy.CanImport(r.Actor, action, rec) {
		return nil, api.AuthorizationError()
	}
	return rec, nil
}

// respond answers with imports and the actor's policies on them: the
// first import, or all of them with the page when page is set.
func respond(r *service.Request, recs []*core.Record, page map[string]any) error {
	users, err := present.ByID(r.E.App, "users", recordField(recs, "createdById"))
	if err != nil {
		return err
	}
	data := make([]map[string]any, len(recs))
	for i, rec := range recs {
		data[i] = present.Import(rec, users[rec.GetString("createdById")])
	}
	body := map[string]any{"data": data, "policies": policy.ImportPolicies(r.Actor, recs)}
	if page != nil {
		body["pagination"] = page
	} else {
		body["data"] = data[0]
	}
	return api.OK(r.E, body)
}

func recordField(recs []*core.Record, field string) []string {
	out := make([]string, len(recs))
	for i, rec := range recs {
		out[i] = rec.GetString(field)
	}
	return out
}

// --- imports.create --------------------------------------------------------

// createBody is ImportsCreateSchema's body: a file import (attachmentId,
// permission) or an integration import (integrationId, input).
type createBody struct {
	service, attachmentID, permission, integrationID string
	input                                            []map[string]any
	collectionID, documentID                         string
}

func readCreate(b api.Body) (*createBody, error) {
	in := &createBody{}
	svc, ok, err := b.OneOf("service", Services...)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, api.ValidationError("service: Required")
	}
	in.service = svc
	if in.collectionID, err = readDestination(b, "collectionId"); err != nil {
		return nil, err
	}
	if in.documentID, err = readDestination(b, "documentId"); err != nil {
		return nil, err
	}
	if slices.Contains(FileServices, svc) {
		if in.attachmentID, err = b.UUID("attachmentId"); err != nil {
			return nil, err
		}
		if in.permission, err = readPermission(b, "permission"); err != nil {
			return nil, err
		}
	} else {
		if in.integrationID, err = b.UUID("integrationId"); err != nil {
			return nil, err
		}
		if in.input, err = readInput(b); err != nil {
			return nil, err
		}
	}
	if in.collectionID != "" && in.documentID != "" {
		return nil, api.ValidationError("Only one of collectionId or documentId may be set")
	}
	if (in.collectionID != "" || in.documentID != "") && in.hasPermission() {
		return nil, api.ValidationError("permission cannot be set when importing into an existing destination")
	}
	return in, nil
}

// hasPermission reports whether the body sets a permission for the
// collections the import creates.
func (in *createBody) hasPermission() bool {
	if in.permission != "" {
		return true
	}
	return slices.ContainsFunc(in.input, func(item map[string]any) bool { return item["permission"] != nil })
}

// readDestination reads an optional destination id. Unlike
// Body.OptionalUUID, null is refused, as z.uuid().optional() does.
func readDestination(b api.Body, key string) (string, error) {
	if b.IsNull(key) {
		return "", api.ValidationError("%s: Invalid input: expected string, received null", key)
	}
	return b.OptionalUUID(key)
}

// readPermission reads an optional CollectionPermission. Unlike Body.OneOf,
// null is refused, as z.enum().optional() does.
func readPermission(b api.Body, key string) (string, error) {
	if b.IsNull(key) {
		return "", api.ValidationError("%s: must be one of %s", key, strings.Join(policy.Permissions, ", "))
	}
	v, _, err := b.OneOf(key, policy.Permissions...)
	return v, err
}

// readInput reads a Notion import's input: at least one item, each
// NotionImportInputItemSchema, keeping only the keys the schema knows as
// zod does.
func readInput(b api.Body) ([]map[string]any, error) {
	var raw []json.RawMessage
	if !b.Set("input") || json.Unmarshal(b["input"], &raw) != nil {
		return nil, api.ValidationError("input: Invalid input: expected array")
	}
	if len(raw) == 0 {
		return nil, api.ValidationError("input: Too small: expected array to have >=1 items")
	}
	out := make([]map[string]any, len(raw))
	for i, rawItem := range raw {
		// null decodes to a nil map, and zod refuses it as it does any
		// other value that is not an object.
		var ib api.Body
		if json.Unmarshal(rawItem, &ib) != nil || ib == nil {
			return nil, api.ValidationError("input.%d: Invalid input: expected object", i)
		}
		parsed := map[string]any{}
		prefix := fmt.Sprintf("input.%d.", i)
		err := errors.Join(
			readItem[string](ib, parsed, "permission", prefix, policy.Permissions...),
			readItem[bool](ib, parsed, "synthetic", prefix),
			readItem[string](ib, parsed, "type", prefix, pageTypes...),
			readItem[string](ib, parsed, "externalId", prefix),
		)
		if err != nil {
			return nil, api.ValidationError("%s", strings.SplitN(err.Error(), "\n", 2)[0])
		}
		out[i] = parsed
	}
	return out, nil
}

// readItem copies an optional key of an input item to out, when it is a T
// and, with values, one of them. null is refused, as zod's optional() does.
func readItem[T comparable](ib api.Body, out map[string]any, key, prefix string, values ...T) error {
	if !ib.Has(key) {
		return nil
	}
	v, ok, err := api.Get[T](ib, key)
	if err != nil || !ok || len(values) > 0 && !slices.Contains(values, v) {
		return fmt.Errorf("%s%s: Invalid input", prefix, key)
	}
	out[key] = v
	return nil
}

func create(r *service.Request, b api.Body) error {
	in, err := readCreate(b)
	if err != nil {
		return err
	}
	if !r.Actor.CanTeam("createImport", false) {
		return api.AuthorizationError()
	}
	app := r.E.App
	if err := authorizeDestination(r, app, in); err != nil {
		return err
	}

	imp, err := records.NewIn(app, Collection)
	if err != nil {
		return err
	}
	imp.Load(map[string]any{
		"service":             in.service,
		"state":               policy.ImportCreated,
		"outlineCollectionId": in.collectionID,
		"documentId":          in.documentID,
		"createdById":         r.Actor.ID(),
		"teamId":              r.Actor.TeamID(),
	})

	if in.attachmentID != "" {
		a, err := app.FindRecordById("attachments", in.attachmentID)
		if err != nil {
			return api.NotFoundError()
		}
		if !files.CanManageAttachment(files.ActorFor(r.Actor), a) {
			return api.AuthorizationError()
		}
		input := map[string]any{"externalId": uuid.NewString()}
		if in.permission != "" {
			input["permission"] = in.permission
		}
		imp.Load(map[string]any{
			"name":    truncateWithEllipsis(files.AttachmentName(a), maxNameLength),
			"input":   []any{input},
			"scratch": map[string]any{"storageKey": a.GetString("key")},
		})
	} else {
		integration, err := app.FindRecordById("integrations", in.integrationID)
		if err != nil || !integration.GetDateTime("deletedAt").IsZero() {
			return api.NotFoundError()
		}
		if !policy.CanIntegration(r.Actor, "read", integration) {
			return api.AuthorizationError()
		}
		if integration.GetString("type") != policy.IntegrationTypeImport || integration.GetString("service") != in.service {
			return api.ValidationError("Integration does not match the import service")
		}
		var settings struct {
			ExternalWorkspace struct {
				Name string `json:"name"`
			} `json:"externalWorkspace"`
		}
		_ = integration.UnmarshalJSONField("settings", &settings)
		imp.Load(map[string]any{
			"name":          truncateWithEllipsis(settings.ExternalWorkspace.Name, maxNameLength),
			"input":         in.input,
			"integrationId": in.integrationID,
		})
	}
	if err := app.SaveWithContext(r.Audited(reqctx.EventOptions{}), imp); err != nil {
		return err
	}
	return respond(r, []*core.Record{imp}, nil)
}

// authorizeDestination is resolveImportDestination: an import into a
// collection needs createDocument there, and one under a document needs
// createChildDocument on it.
func authorizeDestination(r *service.Request, app core.App, in *createBody) error {
	if in.collectionID != "" {
		rec, err := collections.Find(app, in.collectionID, false)
		if err != nil {
			return err
		}
		if rec == nil {
			return api.NotFoundError()
		}
		c, err := policy.LoadCollection(app, r.Actor, rec)
		if err != nil {
			return err
		}
		if !policy.CanCollection(r.Actor, "createDocument", c) {
			return api.AuthorizationError()
		}
	}
	if in.documentID != "" {
		// Templates are not documents in Outline.
		rec, err := documents.Find(app, in.documentID, false)
		if err != nil {
			return err
		}
		if rec == nil || rec.GetBool("template") {
			return api.NotFoundError()
		}
		docs, err := policy.LoadDocuments(app, r.Actor, []*core.Record{rec}, false)
		if err != nil {
			return err
		}
		if !policy.CanDocument(r.Actor, "createChildDocument", docs[0]) {
			return api.AuthorizationError()
		}
	}
	return nil
}

// truncateWithEllipsis is lodash's truncate: s cut to n characters, the last three of
// them "...", when it is longer.
func truncateWithEllipsis(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-3]) + "..."
}

// --- imports.list ----------------------------------------------------------

func listImports(r *service.Request, b api.Body) error {
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	sort, direction, err := api.ReadSort(b, "createdAt", []string{"createdAt", "updatedAt", "service"})
	if err != nil {
		return err
	}
	svc, ok, err := b.OneOf("service", Services...)
	if err != nil {
		return err
	}
	if !r.Actor.CanTeam("listImports", false) {
		return api.AuthorizationError()
	}
	where := dbx.HashExp{"teamId": r.Actor.TeamID(), "deletedAt": ""}
	if ok {
		where["service"] = svc
	}
	app := r.E.App
	var recs []*core.Record
	err = app.RecordQuery(Collection).AndWhere(where).
		OrderBy("[["+sort+"]] "+direction, "[[id]] "+direction).
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).
		All(&recs)
	if err != nil {
		return err
	}

	// A first page that is not full holds every import.
	total := len(recs)
	if page.Offset > 0 || total == page.Limit {
		n, err := app.CountRecords(Collection, where)
		if err != nil {
			return err
		}
		total = int(n)
	}
	return respond(r, recs, page.Page(total))
}

// --- imports.info ----------------------------------------------------------

func info(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	rec, err := load(r, r.E.App, id, "read")
	if err != nil {
		return err
	}
	return respond(r, []*core.Record{rec}, nil)
}

// --- imports.delete --------------------------------------------------------

// remove is imports.delete: a soft delete, which the imports processors
// see as imports.delete and undo the import's collections and documents.
func remove(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		rec, err := load(r, tx, id, "delete")
		if err != nil {
			return err
		}
		rec.Set("deletedAt", types.NowDateTime())
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "delete"}), rec)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// --- imports.cancel --------------------------------------------------------

func cancel(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	var rec *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		var err error
		if rec, err = load(r, tx, id, "cancel"); err != nil {
			return err
		}
		rec.Set("state", policy.ImportCanceled)
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), rec)
	})
	if err != nil {
		return err
	}
	return respond(r, []*core.Record{rec}, nil)
}
