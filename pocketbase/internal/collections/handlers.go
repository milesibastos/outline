// Package collections ports Outline's collections.* API endpoints
// (server/routes/api/collections) and the Collection model behavior they
// rely on.
package collections

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"
	"github.com/pocketbase/pocketbase/tools/list"
	"github.com/pocketbase/pocketbase/tools/router"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/filter"
	"github.com/milesibastos/outline/pocketbase/internal/fractional"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

var (
	colorRe = regexp.MustCompile(`(?i)(^#[0-9A-F]{6}$)|(^#[0-9A-F]{3}$)`)
	indexRe = regexp.MustCompile(`^[\x20-\x7E]+$`)

	permissions         = []string{policy.PermissionRead, policy.PermissionReadWrite, policy.PermissionAdmin}
	templateManagements = []string{policy.PermissionAdmin, policy.PermissionReadWrite}
	exportFormats       = []string{"json", "outline-markdown", "okf", "html", "textbundle", "pdf", "notion"}
)

// maxReasonLength is DeprecationValidation.maxReasonLength.
const maxReasonLength = 1000

// Register binds the collections.* endpoints.
func Register(app core.App, deps service.Deps) {
	deps = deps.WithDefaults(app)
	h := &handlers{deps: deps}
	events.Register(app, deps.Events, collectionsName, documentsName, usersMembers, groupsMembers,
		"teams", "pins", "imports", "file_operations")
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		h.bind(se.Router)
		return se.Next()
	})
}

type handlers struct {
	deps service.Deps
}

type handlerFunc func(r *service.Request, b api.Body) error

func (h *handlers) bind(r *router.Router[*core.RequestEvent]) {
	g := r.Group("/api").Bind(
		api.Envelope(),
		auth.RequireUser(h.deps.Auth),
		api.RequireCSRFToken(h.deps.SecretKey, auth.SessionCookie),
	)
	perUser := func(n int, window time.Duration) *hook.Handler[*core.RequestEvent] {
		return api.RateLimit(n, window, func(e *core.RequestEvent) string {
			user, _ := auth.CurrentUser(e)
			return "user:" + user.Id
		})
	}
	routes := []struct {
		name  string
		fn    handlerFunc
		limit *hook.Handler[*core.RequestEvent]
	}{
		{"collections.create", h.create, perUser(25, time.Minute)},
		{"collections.duplicate", h.duplicate, perUser(25, time.Minute)},
		{"collections.info", h.info, nil},
		{"collections.documents", h.documents, nil},
		{"collections.import", h.importCollection, perUser(10, time.Hour)},
		{"collections.add_group", h.addGroup, nil},
		{"collections.remove_group", h.removeGroup, nil},
		{"collections.group_memberships", h.groupMemberships, nil},
		{"collections.add_user", h.addUser, perUser(100, time.Hour)},
		{"collections.remove_user", h.removeUser, nil},
		{"collections.memberships", h.memberships, nil},
		{"collections.export", h.export, perUser(50, time.Hour)},
		{"collections.export_all", h.exportAll, perUser(5, time.Hour)},
		{"collections.update", h.update, nil},
		{"collections.list", h.list, nil},
		{"collections.delete", h.delete, nil},
		{"collections.archive", h.archive, nil},
		{"collections.restore", h.restore, nil},
		{"collections.move", h.move, nil},
	}
	for _, rt := range routes {
		route := g.POST("/"+rt.name, h.wrap(rt.fn))
		if rt.limit != nil {
			route.Bind(rt.limit)
		}
	}
}

func (h *handlers) wrap(fn handlerFunc) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		b, err := api.ReadBody(e)
		if err != nil {
			return err
		}
		return fn(service.NewRequest(e, h.deps), b)
	}
}

// --- helpers ---------------------------------------------------------------

// readID reads the id field: a uuid or a urlId slug (zodIdType).
func readID(b api.Body, key string) (string, error) {
	id, err := b.Required(key)
	if err != nil {
		return "", err
	}
	if u, s := urls.ParseID(id); u == "" && s == "" {
		return "", api.ValidationError("%s: Must be a valid UUID or slug", key)
	}
	return id, nil
}

// readUUID reads a key that must be a uuid (z.uuid()).
func readUUID(b api.Body, key string) (string, error) {
	raw, err := b.Required(key)
	if err != nil {
		return "", err
	}
	id, ok := urls.CanonicalUUID(raw)
	if !ok {
		return "", api.ValidationError("%s: Invalid UUID", key)
	}
	return id, nil
}

// readReason reads a deprecation reason, trimmed. set reports whether it
// was sent (null included).
func readReason(b api.Body, key string) (reason string, set bool, err error) {
	if !b.Has(key) {
		return "", false, nil
	}
	reason, err = b.String(key)
	reason = strings.TrimSpace(reason)
	if err == nil && len([]rune(reason)) > maxReasonLength {
		err = api.ValidationError("%s: Too big: expected string to have <=%d characters", key, maxReasonLength)
	}
	return reason, true, err
}

// loadCollection finds a collection for the actor with their memberships.
// A missing collection is a 404 when rejectOnEmpty, otherwise the
// authorization error Outline's authorize() gives a null collection.
func loadCollection(r *service.Request, app core.App, id string, rejectOnEmpty, withDeleted bool) (*policy.Collection, error) {
	rec, err := Find(app, id, withDeleted)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		if rejectOnEmpty {
			return nil, api.NotFoundError()
		}
		return nil, api.AuthorizationError()
	}
	return policy.LoadCollection(app, r.Actor, rec)
}

func authorize(r *service.Request, action string, c *policy.Collection) error {
	if !policy.CanCollection(r.Actor, action, c) {
		return api.AuthorizationError()
	}
	return nil
}

// respond presents a collection with its policy.
func (h *handlers) respond(r *service.Request, c *core.Record) error {
	loaded, err := policy.LoadCollection(r.E.App, r.Actor, c)
	if err != nil {
		return err
	}
	data, err := r.Present.Collection(r.Ctx, c, present.CollectionOptions{})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"data":     data,
		"policies": []policy.Policy{policy.CollectionPolicy(r.Actor, loaded)},
	})
}

// readContent reads description and data, which are exclusive.
func readContent(b api.Body) (description string, descriptionSet bool, data json.RawMessage, dataSet bool, err error) {
	if b.Set("description") && b.Set("data") {
		return "", false, nil, false, api.ValidationError("Only one of description or data may be provided")
	}
	if descriptionSet = b.Has("description"); descriptionSet {
		if description, err = b.String("description"); err != nil {
			return
		}
	}
	if dataSet = b.Has("data"); dataSet && !b.IsNull("data") {
		data = b["data"]
		var doc struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(data, &doc) != nil || doc.Type != "doc" {
			err = api.ValidationError("data: Invalid ProseMirror document")
		}
	}
	return
}

func readColor(b api.Body) (string, error) {
	color, err := b.String("color")
	if err == nil && color != "" && !colorRe.MatchString(color) {
		err = api.ValidationError("color: Must be a hex value (please use format #FFFFFF)")
	}
	return color, err
}

func readIndex(b api.Body, required bool) (string, error) {
	var index string
	var err error
	if required {
		index, err = b.Required("index")
	} else {
		index, err = b.String("index")
	}
	if err == nil && (index != "" || required) && (!indexRe.MatchString(index) || len(index) > 256) {
		err = api.ValidationError("index: Must be between x20 to x7E ASCII")
	}
	return index, err
}

func readSort(b api.Body) (map[string]any, bool, error) {
	sort, ok, err := api.Get[struct {
		Field     string `json:"field"`
		Direction string `json:"direction"`
	}](b, "sort")
	if err != nil || !ok {
		return nil, false, err
	}
	if (sort.Field != "title" && sort.Field != "index") || (sort.Direction != "asc" && sort.Direction != "desc") {
		return nil, false, api.ValidationError("sort: Invalid input")
	}
	return map[string]any{"field": sort.Field, "direction": sort.Direction}, true, nil
}

func readOwnerIDs(b api.Body) ([]string, bool, error) {
	ids, ok, err := api.Get[[]string](b, "ownerIds")
	if err != nil || !ok {
		return nil, false, err
	}
	if len(ids) > maxOwners {
		return nil, false, api.ValidationError("ownerIds: Too big: expected array to have <=%d items", maxOwners)
	}
	for i, id := range ids {
		canonical, valid := urls.CanonicalUUID(id)
		if !valid {
			return nil, false, api.ValidationError("ownerIds: Invalid UUID")
		}
		ids[i] = canonical
	}
	return ids, true, nil
}

// --- collections.create ----------------------------------------------------

func (h *handlers) create(r *service.Request, b api.Body) error {
	name, err := b.Required("name")
	if err != nil {
		return err
	}
	color, err := readColor(b)
	if err != nil {
		return err
	}
	description, _, data, dataSet, err := readContent(b)
	if err != nil {
		return err
	}
	permission, _, err := b.OneOf("permission", permissions...)
	if err != nil {
		return err
	}
	sharing, err := b.Bool("sharing", true)
	if err != nil {
		return err
	}
	icon, err := b.String("icon")
	if err != nil {
		return err
	}
	sort, ok, err := readSort(b)
	if err != nil {
		return err
	}
	if !ok {
		sort = defaultSort
	}
	index, err := readIndex(b, false)
	if err != nil {
		return err
	}
	commenting, commentingSet, err := api.Get[bool](b, "commenting")
	if err != nil {
		return err
	}
	templateManagement, ok, err := b.OneOf("templateManagement", templateManagements...)
	if err != nil {
		return err
	}
	if !ok {
		templateManagement = policy.PermissionAdmin
	}
	ownerIDs, _, err := readOwnerIDs(b)
	if err != nil {
		return err
	}
	if !policy.CanCreateCollection(r.Actor) {
		return api.AuthorizationError()
	}

	var created *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := newRecord(tx, collectionsName)
		if err != nil {
			return err
		}
		c.Load(map[string]any{
			"name":               name,
			"icon":               icon,
			"color":              color,
			"teamId":             r.Actor.TeamID(),
			"createdById":        r.Actor.ID(),
			"permission":         permission,
			"sharing":            sharing,
			"sort":               sort,
			"templateManagement": templateManagement,
			"urlId":              urls.NewURLID(),
		})
		if commentingSet {
			c.Set("commenting", commenting)
		}
		if dataSet && data != nil {
			c.Set("content", data)
		} else {
			c.Set("description", description)
		}
		if err := syncContent(r.Ctx, h.deps.Content, c, !dataSet, dataSet); err != nil {
			return err
		}
		if index != "" {
			index, err = removeIndexCollision(tx, r.Actor.TeamID(), index, "")
		} else {
			var first string
			if first, err = firstIndex(tx, r.Actor.TeamID()); err == nil {
				index, err = fractional.Between("", first)
			}
		}
		if err != nil {
			return err
		}
		c.Set("index", index)
		if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), c); err != nil {
			return err
		}
		if err := addCreatorMembership(r.Ctx, tx, c); err != nil {
			return err
		}

		// Owners can only be checked once the collection exists.
		if len(ownerIDs) > 0 {
			loaded, err := policy.LoadCollection(tx, r.Actor, c)
			if err != nil {
				return err
			}
			if err := authorize(r, "manageOwners", loaded); err != nil {
				return err
			}
			if err := h.setOwners(r, tx, c, ownerIDs); err != nil {
				return err
			}
		}
		created = c
		return nil
	})
	if err != nil {
		return err
	}
	return h.respond(r, created)
}

// setOwners validates and saves the collection's owners, records their
// events and gives the new owners the manage permission.
func (h *handlers) setOwners(r *service.Request, tx core.App, c *core.Record, ownerIDs []string) error {
	before := c.GetStringSlice("ownerIds")
	ids, err := validateOwners(tx, r.Actor, ownerIDs, before)
	if err != nil {
		return err
	}
	if sameSet(ids, before) {
		return nil
	}
	c.Set("ownerIds", ids)
	if err := tx.SaveWithContext(r.Ctx, c); err != nil {
		return err
	}
	return h.ownersChanged(r, tx, c, before, ids)
}

// ownersChanged records owner events and grants new owners access.
func (h *handlers) ownersChanged(r *service.Request, tx core.App, c *core.Record, before, after []string) error {
	var added []string
	for _, opts := range ownerEvents(before, after) {
		if err := h.recordEvent(r, tx, c, opts); err != nil {
			return err
		}
		if opts.Name == "add_owner" {
			added = append(added, opts.UserID)
		}
	}
	return grantOwnerAccess(r.Ctx, tx, c.Id, added, r.Actor.ID())
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

// --- collections.duplicate -------------------------------------------------

func (h *handlers) duplicate(r *service.Request, b api.Body) error {
	id, err := readID(b, "id")
	if err != nil {
		return err
	}
	name, err := b.String("name")
	if err != nil {
		return err
	}
	var duplicated *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := loadCollection(r, tx, id, true, false)
		if err != nil {
			return err
		}
		if err := authorize(r, "duplicate", c); err != nil {
			return err
		}
		if !b.Has("name") {
			name = c.GetString("name")
		}
		d, err := newRecord(tx, collectionsName)
		if err != nil {
			return err
		}
		var meta map[string]any
		_ = c.UnmarshalJSONField("sourceMetadata", &meta)
		if meta == nil {
			meta = map[string]any{}
		}
		meta["originalCollectionId"] = c.Id
		d.Load(map[string]any{
			"name":               name,
			"content":            c.Get("content"),
			"description":        c.GetString("description"),
			"icon":               c.GetString("icon"),
			"color":              c.GetString("color"),
			"teamId":             r.Actor.TeamID(),
			"createdById":        r.Actor.ID(),
			"permission":         c.GetString("permission"),
			"sharing":            c.GetBool("sharing"),
			"sort":               c.Get("sort"),
			"commenting":         c.Get("commenting"),
			"templateManagement": c.GetString("templateManagement"),
			"sourceMetadata":     meta,
			"urlId":              urls.NewURLID(),
		})
		first, err := firstIndex(tx, r.Actor.TeamID())
		if err != nil {
			return err
		}
		index, err := fractional.Between("", first)
		if err != nil {
			return err
		}
		d.Set("index", index)
		if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), d); err != nil {
			return err
		}
		if err := addCreatorMembership(r.Ctx, tx, d); err != nil {
			return err
		}
		duplicated = d
		// The documents are copied by a background task once committed.
		return h.deps.Jobs.Enqueue(tx, "DuplicateCollectionDocumentsTask", map[string]any{
			"collectionId":         d.Id,
			"originalCollectionId": c.Id,
			"actorId":              r.Actor.ID(),
			"ip":                   r.E.RealIP(),
		})
	})
	if err != nil {
		return err
	}
	return h.respond(r, duplicated)
}

// --- collections.info and collections.documents ----------------------------

func (h *handlers) info(r *service.Request, b api.Body) error {
	id, err := readID(b, "id")
	if err != nil {
		return err
	}
	c, err := loadCollection(r, r.E.App, id, true, false)
	if err != nil {
		return err
	}
	if err := authorize(r, "read", c); err != nil {
		return err
	}
	return h.respond(r, c.Record)
}

func (h *handlers) documents(r *service.Request, b api.Body) error {
	id, err := readID(b, "id")
	if err != nil {
		return err
	}
	c, err := loadCollection(r, r.E.App, id, false, false)
	if err != nil {
		return err
	}
	if err := authorize(r, "readDocument", c); err != nil {
		return err
	}
	structure := present.JSON(c.Record, "documentStructure")
	if structure == nil {
		structure = []any{}
	}
	return api.OK(r.E, map[string]any{"data": structure})
}

// --- collections.import ----------------------------------------------------

func (h *handlers) importCollection(r *service.Request, b api.Body) error {
	permission, _, err := b.OneOf("permission", permissions...)
	if err != nil {
		return err
	}
	attachmentID, err := readUUID(b, "attachmentId")
	if err != nil {
		return err
	}
	format, ok, err := b.OneOf("format", "json", "outline-markdown")
	if err != nil {
		return err
	}
	if !ok {
		format = "json"
	}
	if !policy.CanImportCollection(r.Actor) {
		return api.AuthorizationError()
	}
	return r.E.App.RunInTransaction(func(tx core.App) error {
		attachment, err := tx.FindRecordById("attachments", attachmentID)
		// Attachments are readable by members of their workspace.
		if err != nil || attachment.GetString("teamId") != r.Actor.TeamID() {
			return api.AuthorizationError()
		}
		integration := "json"
		if format == "outline-markdown" {
			integration = "markdown"
		}
		input := map[string]any{"externalId": uuid.NewString()}
		if permission != "" {
			input["permission"] = permission
		}
		imp, err := newRecord(tx, "imports")
		if err != nil {
			return err
		}
		name := []rune(attachment.GetString("name"))
		if len(name) > maxImportNameLength {
			name = name[:maxImportNameLength]
		}
		imp.Load(map[string]any{
			"name":        string(name),
			"service":     integration,
			"state":       "created",
			"input":       []any{input},
			"scratch":     map[string]any{"storageKey": attachment.GetString("key")},
			"createdById": r.Actor.ID(),
			"teamId":      r.Actor.TeamID(),
		})
		if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), imp); err != nil {
			return err
		}
		return api.OK(r.E, map[string]any{"success": true})
	})
}

// maxImportNameLength is ImportValidation.maxNameLength.
const maxImportNameLength = 100

// --- memberships -----------------------------------------------------------

func (h *handlers) addUser(r *service.Request, b api.Body) error {
	id, err := readID(b, "id")
	if err != nil {
		return err
	}
	userID, err := readUUID(b, "userId")
	if err != nil {
		return err
	}
	permission, _, err := b.OneOf("permission", permissions...)
	if err != nil {
		return err
	}
	owner, ownerSet, err := api.Get[bool](b, "owner")
	if err != nil {
		return err
	}
	if owner && permission != "" && permission != policy.PermissionAdmin {
		return api.ValidationError("Owners must have the manage permission")
	}

	return r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := loadCollection(r, tx, id, false, false)
		if err != nil {
			return err
		}
		if err := authorize(r, "manageUsers", c); err != nil {
			return err
		}
		user, err := findTeamUser(tx, r.Actor, userID)
		if err != nil {
			return err
		}
		before := c.GetStringSlice("ownerIds")

		if owner {
			if err := authorize(r, "manageOwners", c); err != nil {
				return err
			}
			if !slices.Contains(before, userID) {
				if err := h.setOwners(r, tx, c.Record, append(slices.Clone(before), userID)); err != nil {
					return err
				}
			} else if err := grantOwnerAccess(r.Ctx, tx, c.Id, []string{userID}, r.Actor.ID()); err != nil {
				return err
			}
			m, err := findMembership(tx, usersMembers, c.Id, "userId", userID)
			if err != nil {
				return err
			}
			presented, err := r.Present.Collection(r.Ctx, c.Record, present.CollectionOptions{})
			if err != nil {
				return err
			}
			return api.OK(r.E, map[string]any{"data": map[string]any{
				"users":       []any{present.User(user)},
				"memberships": []any{present.Membership(m)},
				"collections": []any{presented},
			}})
		}

		m, err := saveUserMembership(r.Ctx, tx, c.Id, userID, permission, userDefaultPermission(user), r.Actor.ID())
		if err != nil {
			return err
		}
		// Owners must be able to manage the collection, so other access
		// removes the ownership.
		if (ownerSet && !owner) || m.GetString("permission") != policy.PermissionAdmin {
			if err := h.removeOwner(r, tx, c.Record, userID); err != nil {
				return err
			}
		}
		collections := []any{}
		if !sameSet(before, c.GetStringSlice("ownerIds")) {
			presented, err := r.Present.Collection(r.Ctx, c.Record, present.CollectionOptions{})
			if err != nil {
				return err
			}
			collections = append(collections, presented)
		}
		return api.OK(r.E, map[string]any{"data": map[string]any{
			"users":       []any{present.User(user)},
			"memberships": []any{present.Membership(m)},
			"collections": collections,
		}})
	})
}

// removeOwner removes a user from the collection's owners, keeping their
// access.
func (h *handlers) removeOwner(r *service.Request, tx core.App, c *core.Record, userID string) error {
	before := c.GetStringSlice("ownerIds")
	if !slices.Contains(before, userID) {
		return nil
	}
	after := slices.DeleteFunc(slices.Clone(before), func(id string) bool { return id == userID })
	c.Set("ownerIds", after)
	if err := tx.SaveWithContext(r.Ctx, c); err != nil {
		return err
	}
	return h.ownersChanged(r, tx, c, before, after)
}

// findTeamUser finds a user the actor may read: one of their workspace.
func findTeamUser(app core.App, actor *policy.Actor, id string) (*core.Record, error) {
	user, err := app.FindRecordById("users", id)
	if err != nil || user.GetString("teamId") != actor.TeamID() {
		return nil, api.AuthorizationError()
	}
	return user, nil
}

func (h *handlers) removeUser(r *service.Request, b api.Body) error {
	id, err := readID(b, "id")
	if err != nil {
		return err
	}
	userID, err := readUUID(b, "userId")
	if err != nil {
		return err
	}
	return r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := loadCollection(r, tx, id, false, false)
		if err != nil {
			return err
		}
		if err := authorize(r, "manageUsers", c); err != nil {
			return err
		}
		if _, err := findTeamUser(tx, r.Actor, userID); err != nil {
			return err
		}
		m, err := findMembership(tx, usersMembers, c.Id, "userId", userID)
		if err != nil {
			return err
		}
		if m == nil {
			return api.InvalidRequestError("User is not a collection member")
		}
		if m.GetString("permission") == policy.PermissionAdmin {
			if err := checkLastManager(tx, c.Id); err != nil {
				return err
			}
		}
		if err := tx.DeleteWithContext(membershipEvent(r.Ctx, "remove_user", nil), m); err != nil {
			return err
		}
		if err := h.removeOwner(r, tx, c.Record, userID); err != nil {
			return err
		}
		h.disconnect(r, userID)
		return api.OK(r.E, map[string]any{"success": true})
	})
}

// disconnect closes the collaboration connections of a user whose access
// may have shrunk. It runs after the response, and failures are logged.
func (h *handlers) disconnect(r *service.Request, userID string) {
	if err := h.deps.Collab.Disconnect(r.Ctx, content.DisconnectTarget{UserIDs: []string{userID}}); err != nil {
		r.E.App.Logger().Warn("Failed to disconnect collaboration", "userId", userID, "error", err)
	}
}

func (h *handlers) memberships(r *service.Request, b api.Body) error {
	id, err := readID(b, "id")
	if err != nil {
		return err
	}
	query, err := b.String("query")
	if err != nil {
		return err
	}
	permission, _, err := b.OneOf("permission", permissions...)
	if err != nil {
		return err
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	c, err := loadCollection(r, r.E.App, id, false, false)
	if err != nil {
		return err
	}
	if err := authorize(r, "read", c); err != nil {
		return err
	}

	where := func(q *dbx.SelectQuery) *dbx.SelectQuery {
		q = q.From(usersMembers+" m").InnerJoin("users u", dbx.NewExp("u.id = m.userId AND u.deletedAt = ''")).
			Where(dbx.HashExp{"m.outlineCollectionId": c.Id})
		if permission != "" {
			q = q.AndWhere(dbx.HashExp{"m.permission": permission})
		}
		if query != "" {
			q = q.AndWhere(dbx.Like("u.name", query))
		}
		return q
	}
	var total int
	if err := where(r.E.App.DB().Select("count(*)")).Row(&total); err != nil {
		return err
	}
	var ids []string
	if err := where(r.E.App.DB().Select("m.id")).OrderBy("m.createdAt DESC").
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).Column(&ids); err != nil {
		return err
	}
	ms, err := r.E.App.FindRecordsByIds(usersMembers, ids)
	if err != nil {
		return err
	}
	ms = inOrder(ms, ids)
	userIDs := make([]string, len(ms))
	for i, m := range ms {
		userIDs[i] = m.GetString("userId")
	}
	users, err := r.E.App.FindRecordsByIds("users", list.NonzeroUniques(userIDs))
	if err != nil {
		return err
	}
	byID := map[string]*core.Record{}
	for _, u := range users {
		byID[u.Id] = u
	}
	memberships := make([]any, len(ms))
	presentedUsers := make([]any, len(ms))
	for i, m := range ms {
		memberships[i] = present.Membership(m)
		presentedUsers[i] = present.User(byID[m.GetString("userId")])
	}
	return api.OK(r.E, map[string]any{
		"pagination": page.Page(total),
		"data":       map[string]any{"memberships": memberships, "users": presentedUsers},
	})
}

// inOrder sorts records in the order of ids.
func inOrder(recs []*core.Record, ids []string) []*core.Record {
	slices.SortFunc(recs, func(a, b *core.Record) int {
		return slices.Index(ids, a.Id) - slices.Index(ids, b.Id)
	})
	return recs
}

func (h *handlers) addGroup(r *service.Request, b api.Body) error {
	id, err := readID(b, "id")
	if err != nil {
		return err
	}
	groupID, err := readUUID(b, "groupId")
	if err != nil {
		return err
	}
	permission, _, err := b.OneOf("permission", permissions...)
	if err != nil {
		return err
	}
	return r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := loadCollection(r, tx, id, false, false)
		if err != nil {
			return err
		}
		if err := authorize(r, "manageUsers", c); err != nil {
			return err
		}
		if _, err := findTeamGroup(tx, r.Actor, groupID); err != nil {
			return err
		}
		m, err := findMembership(tx, groupsMembers, c.Id, "groupId", groupID)
		if err != nil {
			return err
		}
		switch {
		case m == nil:
			if m, err = newRecord(tx, groupsMembers); err != nil {
				return err
			}
			if permission == "" {
				permission = policy.PermissionReadWrite
			}
			m.Load(map[string]any{
				"outlineCollectionId": c.Id,
				"groupId":             groupID,
				"permission":          permission,
				"createdById":         r.Actor.ID(),
			})
			if err := tx.SaveWithContext(membershipEvent(r.Ctx, "add_group", map[string]any{"membershipId": m.Id, "isNew": true}), m); err != nil {
				return err
			}
		case permission != "" && permission != m.GetString("permission"):
			m.Set("permission", permission)
			if err := tx.SaveWithContext(membershipEvent(r.Ctx, "add_group", map[string]any{"membershipId": m.Id, "isNew": false}), m); err != nil {
				return err
			}
		}
		return api.OK(r.E, map[string]any{"data": map[string]any{
			"groupMemberships": []any{present.GroupMembership(m)},
		}})
	})
}

// findTeamGroup finds a group the actor may read: one of their workspace.
func findTeamGroup(app core.App, actor *policy.Actor, id string) (*core.Record, error) {
	group, err := app.FindRecordById("groups", id)
	if err != nil || group.GetString("teamId") != actor.TeamID() || !group.GetDateTime("deletedAt").IsZero() {
		return nil, api.AuthorizationError()
	}
	return group, nil
}

func (h *handlers) removeGroup(r *service.Request, b api.Body) error {
	id, err := readID(b, "id")
	if err != nil {
		return err
	}
	groupID, err := readUUID(b, "groupId")
	if err != nil {
		return err
	}
	return r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := loadCollection(r, tx, id, false, false)
		if err != nil {
			return err
		}
		if err := authorize(r, "manageUsers", c); err != nil {
			return err
		}
		if _, err := findTeamGroup(tx, r.Actor, groupID); err != nil {
			return err
		}
		m, err := findMembership(tx, groupsMembers, c.Id, "groupId", groupID)
		if err != nil {
			return err
		}
		if m == nil {
			return api.InvalidRequestError("This group is not a part of the collection")
		}
		if err := tx.DeleteWithContext(membershipEvent(r.Ctx, "remove_group", map[string]any{"membershipId": m.Id}), m); err != nil {
			return err
		}
		if err := h.deps.Collab.Disconnect(r.Ctx, content.DisconnectTarget{GroupID: groupID}); err != nil {
			r.E.App.Logger().Warn("Failed to disconnect collaboration", "groupId", groupID, "error", err)
		}
		return api.OK(r.E, map[string]any{"success": true})
	})
}

func (h *handlers) groupMemberships(r *service.Request, b api.Body) error {
	id, err := readID(b, "id")
	if err != nil {
		return err
	}
	query, err := b.String("query")
	if err != nil {
		return err
	}
	permission, _, err := b.OneOf("permission", permissions...)
	if err != nil {
		return err
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	c, err := loadCollection(r, r.E.App, id, false, false)
	if err != nil {
		return err
	}
	if err := authorize(r, "read", c); err != nil {
		return err
	}
	where := func(q *dbx.SelectQuery) *dbx.SelectQuery {
		q = q.From(groupsMembers+" m").InnerJoin("groups g", dbx.NewExp("g.id = m.groupId AND g.deletedAt = ''")).
			Where(dbx.HashExp{"m.outlineCollectionId": c.Id})
		if permission != "" {
			q = q.AndWhere(dbx.HashExp{"m.permission": permission})
		}
		if query != "" {
			q = q.AndWhere(dbx.Like("g.name", query))
		}
		return q
	}
	var total int
	if err := where(r.E.App.DB().Select("count(*)")).Row(&total); err != nil {
		return err
	}
	var ids []string
	if err := where(r.E.App.DB().Select("m.id")).OrderBy("m.createdAt DESC").
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).Column(&ids); err != nil {
		return err
	}
	ms, err := r.E.App.FindRecordsByIds(groupsMembers, ids)
	if err != nil {
		return err
	}
	ms = inOrder(ms, ids)
	memberships := make([]any, len(ms))
	groups := make([]any, len(ms))
	for i, m := range ms {
		memberships[i] = present.GroupMembership(m)
		g, err := r.E.App.FindRecordById("groups", m.GetString("groupId"))
		if err != nil {
			return err
		}
		if groups[i], err = present.Group(r.E.App, g); err != nil {
			return err
		}
	}
	return api.OK(r.E, map[string]any{
		"pagination": page.Page(total),
		"data":       map[string]any{"groupMemberships": memberships, "groups": groups},
	})
}

// --- exports ---------------------------------------------------------------

func readExportOptions(b api.Body) (format string, includeAttachments bool, err error) {
	format, ok, err := b.OneOf("format", exportFormats...)
	if err != nil {
		return "", false, err
	}
	if !ok {
		format = "outline-markdown"
	}
	includeAttachments, err = b.Bool("includeAttachments", true)
	return format, includeAttachments, err
}

func (h *handlers) export(r *service.Request, b api.Body) error {
	if r.Actor.IsViewer() || r.Actor.IsGuest() {
		return api.AuthorizationError()
	}
	id, err := readID(b, "id")
	if err != nil {
		return err
	}
	format, includeAttachments, err := readExportOptions(b)
	if err != nil {
		return err
	}
	return r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := loadCollection(r, tx, id, false, false)
		if err != nil {
			return err
		}
		if err := authorize(r, "export", c); err != nil {
			return err
		}
		options := map[string]any{"includeAttachments": includeAttachments, "includePrivate": true}
		if owner := c.GetString("ownerId"); owner != "" {
			options["personalOwnerId"] = owner
		}
		return h.createExport(r, tx, c.Record, c.GetString("name"), format, options)
	})
}

func (h *handlers) exportAll(r *service.Request, b api.Body) error {
	if !r.Actor.IsAdmin() {
		return api.AuthorizationError()
	}
	format, includeAttachments, err := readExportOptions(b)
	if err != nil {
		return err
	}
	includePrivate, err := b.Bool("includePrivate", true)
	if err != nil {
		return err
	}
	return r.E.App.RunInTransaction(func(tx core.App) error {
		options := map[string]any{"includeAttachments": includeAttachments, "includePrivate": includePrivate}
		return h.createExport(r, tx, nil, r.Actor.Team.GetString("name"), format, options)
	})
}

// createExport is FileOperation.createExport. The export task runs from the
// file_operations.create event.
func (h *handlers) createExport(r *service.Request, tx core.App, c *core.Record, name, format string, options map[string]any) error {
	op, err := newRecord(tx, "file_operations")
	if err != nil {
		return err
	}
	op.Load(map[string]any{
		"type":               "export",
		"state":              "creating",
		"format":             format,
		"key":                exportKey(name, r.Actor.TeamID(), format),
		"size":               0,
		"userId":             r.Actor.ID(),
		"teamId":             r.Actor.TeamID(),
		"includeAttachments": options["includeAttachments"],
		"options":            options,
	})
	if c != nil {
		op.Set("outlineCollectionId", c.Id)
	}
	if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), op); err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"success": true,
		"data":    map[string]any{"fileOperation": presentFileOperation(op, name, r.Actor.User)},
	})
}

// exportKey is FileOperation.getExportKey.
func exportKey(name, teamID, format string) string {
	prefix := []rune(name)
	if len(prefix) > 100 {
		prefix = prefix[:100]
	}
	fileName := strings.ReplaceAll(string(prefix)+"-export."+strings.Replace(format, "outline-", "", 1)+".zip", "#", "")
	return files.SanitizeKey("uploads/" + teamID + "/" + uuid.NewString() + "/" + fileName)
}

// presentFileOperation is presentFileOperation.
func presentFileOperation(op *core.Record, name string, user *core.Record) map[string]any {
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

// --- collections.update ----------------------------------------------------

func (h *handlers) update(r *service.Request, b api.Body) error {
	id, err := readID(b, "id")
	if err != nil {
		return err
	}
	reason, reasonSet, err := readReason(b, "deprecatedReason")
	if err != nil {
		return err
	}
	name, err := b.String("name")
	if err != nil {
		return err
	}
	description, descriptionSet, data, dataSet, err := readContent(b)
	if err != nil {
		return err
	}
	color, err := readColor(b)
	if err != nil {
		return err
	}
	icon, err := b.String("icon")
	if err != nil {
		return err
	}
	permission, _, err := b.OneOf("permission", permissions...)
	if err != nil {
		return err
	}
	sort, sortSet, err := readSort(b)
	if err != nil {
		return err
	}
	sharing, sharingSet, err := api.Get[bool](b, "sharing")
	if err != nil {
		return err
	}
	commenting, _, err := api.Get[bool](b, "commenting")
	if err != nil {
		return err
	}
	templateManagement, _, err := b.OneOf("templateManagement", templateManagements...)
	if err != nil {
		return err
	}
	ownerIDs, ownersSet, err := readOwnerIDs(b)
	if err != nil {
		return err
	}

	onlyReason := reasonSet
	for key := range b {
		if key != "id" && key != "deprecatedReason" {
			onlyReason = false
		}
	}

	var updated *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := loadCollection(r, tx, id, false, false)
		if err != nil {
			return err
		}
		action := "update"
		if onlyReason {
			action = "updateDeprecatedReason"
		}
		if err := authorize(r, action, c); err != nil {
			return err
		}
		if ownersSet {
			if err := authorize(r, "manageOwners", c); err != nil {
				return err
			}
		}
		updated = c.Record

		if reasonSet {
			if err := authorize(r, "updateDeprecatedReason", c); err != nil {
				return err
			}
			if c.GetDateTime("archivedAt").IsZero() || !c.GetDateTime("deletedAt").IsZero() {
				return api.ValidationError("The collection must be archived")
			}
			if reason == c.GetString("deprecatedReason") {
				return nil
			}
			c.Set("deprecatedReason", reason)
			return tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), c.Record)
		}

		// Making the collection private gives the actor the manage
		// permission, so someone can still manage it.
		if b.Has("permission") && permission != policy.PermissionReadWrite && c.GetString("permission") == policy.PermissionReadWrite {
			existing, err := findMembership(tx, usersMembers, c.Id, "userId", r.Actor.ID())
			if err != nil {
				return err
			}
			if existing == nil {
				m, err := newRecord(tx, usersMembers)
				if err != nil {
					return err
				}
				m.Load(map[string]any{
					"outlineCollectionId": c.Id,
					"userId":              r.Actor.ID(),
					"permission":          policy.PermissionAdmin,
					"createdById":         r.Actor.ID(),
				})
				if err := tx.SaveWithContext(reqctx.WithoutEvent(r.Ctx), m); err != nil {
					return err
				}
			}
		}

		before := c.GetStringSlice("ownerIds")
		if ownersSet {
			ids, err := validateOwners(tx, r.Actor, ownerIDs, before)
			if err != nil {
				return err
			}
			if !sameSet(ids, before) {
				c.Set("ownerIds", ids)
			}
		}

		if c.IsPersonal() {
			if b.Has("name") && strings.TrimSpace(name) != c.GetString("name") {
				return api.ValidationError("A personal collection cannot be renamed")
			}
			if b.Set("permission") {
				return api.ValidationError("A personal collection must stay private")
			}
		}
		if b.Has("name") {
			c.Set("name", strings.TrimSpace(name))
		}
		if descriptionSet {
			c.Set("description", description)
		}
		if dataSet {
			c.Set("content", data)
		}
		if b.Has("icon") {
			c.Set("icon", icon)
		}
		if b.Has("color") {
			c.Set("color", color)
		}
		if b.Has("permission") {
			c.Set("permission", permission)
		}
		if sharingSet {
			c.Set("sharing", sharing)
		}
		if sortSet {
			c.Set("sort", sort)
		}
		if b.Has("commenting") {
			if b.IsNull("commenting") {
				c.Set("commenting", nil)
			} else {
				c.Set("commenting", commenting)
			}
		}
		if templateManagement != "" {
			c.Set("templateManagement", templateManagement)
		}
		if err := syncContent(r.Ctx, h.deps.Content, c.Record, descriptionSet, dataSet); err != nil {
			return err
		}

		orig := c.Original()
		privacyChanged := orig.GetString("permission") != c.GetString("permission")
		sharingChanged := orig.GetBool("sharing") != c.GetBool("sharing")
		if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), c.Record); err != nil {
			return err
		}
		if privacyChanged || sharingChanged {
			if err := h.recordEvent(r, tx, c.Record, reqctx.EventOptions{Name: "permission_changed"}); err != nil {
				return err
			}
			// A private collection cannot be the team's default.
			if c.GetString("permission") == "" && r.Actor.Team.GetString("defaultCollectionId") == c.Id {
				team, err := tx.FindRecordById("teams", r.Actor.TeamID())
				if err != nil {
					return err
				}
				team.Set("defaultCollectionId", "")
				if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), team); err != nil {
					return err
				}
			}
		}
		return h.ownersChanged(r, tx, c.Record, before, c.GetStringSlice("ownerIds"))
	})
	if err != nil {
		return err
	}
	return h.respond(r, updated)
}

// recordEvent records an event on the collection without saving it.
func (h *handlers) recordEvent(r *service.Request, tx core.App, c *core.Record, opts reqctx.EventOptions) error {
	return events.Record(r.Audited(opts), tx, h.deps.Events, c, "update", nil)
}

// --- collections.list ------------------------------------------------------

// listFilters is collectionListFilter.
var listFilters = filter.Schema{
	"name":        {Kind: filter.String},
	"createdAt":   {Kind: filter.Date},
	"updatedAt":   {Kind: filter.Date},
	"archivedAt":  {Kind: filter.Date},
	"createdById": {Kind: filter.UUID},
	"permission": {
		Kind:      filter.String,
		Operators: []string{"eq", "neq", "in", "notIn", "isNull", "isNotNull"},
		Values:    permissions,
	},
}

func (h *handlers) list(r *service.Request, b api.Body) error {
	includeListOnly, err := b.Bool("includeListOnly", false)
	if err != nil {
		return err
	}
	query, err := b.String("query")
	if err != nil {
		return err
	}
	statusFilter, _, err := api.Get[[]string](b, "statusFilter")
	if err != nil {
		return err
	}
	var filters []filter.Node
	filtersSet := b.Has("filters")
	if filtersSet {
		if filters, err = filter.Parse(b["filters"], listFilters); err != nil {
			return err
		}
	}
	if filtersSet && (b.Has("query") || b.Has("statusFilter")) {
		return api.ValidationError("filters cannot be combined with deprecated parameters query or statusFilter")
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}

	if !filtersSet {
		if query != "" {
			filters = append(filters, filter.Condition("name", "contains", query))
		}
		if slices.Contains(statusFilter, "archived") {
			filters = append(filters, filter.Condition("archivedAt", "isNotNull", nil))
		}
	}
	combined := filter.Combine(filters)
	targetsArchived := filter.HasField(combined, "archivedAt")
	conds := []dbx.Expression{dbx.HashExp{"deletedAt": ""}}
	if !b.Has("statusFilter") && !targetsArchived {
		conds = append(conds, dbx.HashExp{"archivedAt": ""})
	}
	if combined != nil {
		conds = append(conds, filter.Where(combined, nil))
	}

	app := r.E.App
	// Admins can restore any archived collection, private ones included, so
	// they see all of them listed.
	if r.Actor.IsAdmin() && (includeListOnly || targetsArchived) {
		conds = append(conds, dbx.HashExp{"teamId": r.Actor.TeamID()},
			dbx.NewExp("(ownerId = '' OR ownerId = {:user})", dbx.Params{"user": r.Actor.ID()}))
	} else {
		ids, err := accessibleIDs(app, r.Actor)
		if err != nil {
			return err
		}
		conds = append(conds, dbx.HashExp{"teamId": r.Actor.TeamID()}, dbx.In("id", list.ToInterfaceSlice(ids)...))
	}

	total, err := app.CountRecords(collectionsName, conds...)
	if err != nil {
		return err
	}
	var recs []*core.Record
	err = app.RecordQuery(collectionsName).AndWhere(dbx.And(conds...)).
		OrderBy("[[index]] = '' ASC", "[[index]] ASC", "updatedAt DESC").
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).All(&recs)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(recs, func(c *core.Record) bool { return c.GetString("index") == "" }) {
		indexes, err := indexMissing(app, r.Actor.TeamID())
		if err != nil {
			return err
		}
		for _, c := range recs {
			c.Set("index", indexes[c.Id])
		}
	}

	loaded, err := policy.LoadCollections(app, r.Actor, recs)
	if err != nil {
		return err
	}
	data, err := r.Present.Collections(r.Ctx, recs, present.CollectionOptions{})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"pagination": page.Page(int(total)),
		"data":       data,
		"policies":   policy.CollectionPolicies(r.Actor, loaded),
	})
}

// --- delete, archive, restore and move -------------------------------------

func (h *handlers) delete(r *service.Request, b api.Body) error {
	id, err := readID(b, "id")
	if err != nil {
		return err
	}
	reason, reasonSet, err := readReason(b, "reason")
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := loadCollection(r, tx, id, false, false)
		if err != nil {
			return err
		}
		if err := authorize(r, "delete", c); err != nil {
			return err
		}
		if reasonSet {
			c.Set("deprecatedReason", reason)
		}
		if err := lastCollectionCheck(tx, c.GetString("teamId")); err != nil {
			return err
		}
		if err := deleteDocuments(r, tx, c.Record); err != nil {
			return err
		}
		c.Set("deletedAt", now())
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "delete"}), c.Record)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// deleteDocuments soft-deletes the collection's documents that are not
// archived, and removes their pins (Collection.deleteDocuments).
func deleteDocuments(r *service.Request, tx core.App, c *core.Record) error {
	where := dbx.HashExp{"teamId": c.GetString("teamId"), "outlineCollectionId": c.Id, "archivedAt": "", "deletedAt": ""}
	var published []string
	err := tx.DB().Select("id").From(documentsName).Where(where).
		AndWhere(dbx.NewExp("publishedAt != ''")).Column(&published)
	if err != nil {
		return err
	}
	if len(published) > 0 {
		var pins []*core.Record
		if err := tx.RecordQuery("pins").AndWhere(dbx.In("documentId", list.ToInterfaceSlice(published)...)).All(&pins); err != nil {
			return err
		}
		for _, pin := range pins {
			if err := tx.DeleteWithContext(r.Audited(reqctx.EventOptions{}), pin); err != nil {
				return err
			}
		}
	}
	stamp := now().String()
	_, err = tx.DB().Update(documentsName, dbx.Params{
		"lastModifiedById": r.Actor.ID(),
		"deletedById":      r.Actor.ID(),
		"deletedAt":        stamp,
		"updatedAt":        stamp,
	}, where).Execute()
	return err
}

func (h *handlers) archive(r *service.Request, b api.Body) error {
	id, err := readID(b, "id")
	if err != nil {
		return err
	}
	reason, reasonSet, err := readReason(b, "reason")
	if err != nil {
		return err
	}
	var archived *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := loadCollection(r, tx, id, true, false)
		if err != nil {
			return err
		}
		if err := authorize(r, "archive", c); err != nil {
			return err
		}
		if reasonSet {
			c.Set("deprecatedReason", reason)
		}
		archivedAt := now()
		c.Set("archivedAt", archivedAt)
		c.Set("archivedById", r.Actor.ID())
		if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "archive"}), c.Record); err != nil {
			return err
		}
		archived = c.Record
		_, err = tx.DB().Update(documentsName, dbx.Params{
			"lastModifiedById": r.Actor.ID(),
			"archivedAt":       archivedAt.String(),
			"updatedAt":        archivedAt.String(),
		}, dbx.HashExp{"teamId": c.GetString("teamId"), "outlineCollectionId": c.Id, "archivedAt": "", "deletedAt": ""}).Execute()
		return err
	})
	if err != nil {
		return err
	}
	return h.respond(r, archived)
}

func (h *handlers) restore(r *service.Request, b api.Body) error {
	id, err := readID(b, "id")
	if err != nil {
		return err
	}
	var restored *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := loadCollection(r, tx, id, true, false)
		if err != nil {
			return err
		}
		if err := authorize(r, "restore", c); err != nil {
			return err
		}
		// Documents archived with the collection come back with it.
		_, err = tx.DB().Update(documentsName, dbx.Params{
			"lastModifiedById": r.Actor.ID(),
			"archivedAt":       "",
			"deprecatedReason": "",
			"updatedAt":        now().String(),
		}, dbx.HashExp{"teamId": r.Actor.TeamID(), "outlineCollectionId": c.Id, "archivedAt": c.GetString("archivedAt"), "deletedAt": ""}).Execute()
		if err != nil {
			return err
		}
		c.Set("archivedAt", "")
		c.Set("archivedById", "")
		c.Set("deprecatedReason", "")
		if index, err := removeIndexCollision(tx, c.GetString("teamId"), c.GetString("index"), c.Id); err != nil {
			return err
		} else if index != "" {
			c.Set("index", index)
		}
		restored = c.Record
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "restore"}), c.Record)
	})
	if err != nil {
		return err
	}
	return h.respond(r, restored)
}

func (h *handlers) move(r *service.Request, b api.Body) error {
	id, err := readID(b, "id")
	if err != nil {
		return err
	}
	index, err := readIndex(b, true)
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := loadCollection(r, tx, id, false, false)
		if err != nil {
			return err
		}
		if err := authorize(r, "move", c); err != nil {
			return err
		}
		if index, err = removeIndexCollision(tx, c.GetString("teamId"), index, c.Id); err != nil {
			return err
		}
		c.Set("index", index)
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "move"}), c.Record)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true, "data": map[string]any{"index": index}})
}
