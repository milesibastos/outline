// Package collections ports Outline's collections.* API endpoints
// (server/routes/api/collections) and the Collection model behavior they
// rely on.
package collections

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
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
	"github.com/milesibastos/outline/pocketbase/records"
)

var (
	colorRe = regexp.MustCompile(`(?i)(^#[0-9A-F]{6}$)|(^#[0-9A-F]{3}$)`)
	indexRe = regexp.MustCompile(`^[\x20-\x7E]+$`)

	// urlRe is containsUrl, which NotContainsUrl rejects in names.
	urlRe = regexp.MustCompile(`(www\.|file:|http:|https:)[^\s]+[\w]`)

	templateManagements = []string{policy.PermissionAdmin, policy.PermissionReadWrite}
	exportFormats       = []string{"json", "outline-markdown", "okf", "html", "textbundle", "pdf", "notion"}
)

const (
	// maxReasonLength is DeprecationValidation.maxReasonLength.
	maxReasonLength = 2000

	// maxImportNameLength is ImportValidation.maxNameLength.
	maxImportNameLength = 100

	// maxNameLength and maxDescriptionLength are CollectionValidation's,
	// which the Collection model validates on every save.
	maxNameLength        = 100
	maxDescriptionLength = 100 * 1000
)

// Audited are the collections the endpoints write with audit events. Pass
// them to events.Register once, with the app's other audited collections.
// Pins are left out: repo.RegisterHooks audits them.
var Audited = []string{collectionsName, documentsName, usersMembers, groupsMembers, "teams", "imports", "file_operations"}

// Register binds the collections.* endpoints and the Collection model's
// save hook. deps must have its defaults filled (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps) {
	h := &handlers{deps: deps}
	app.OnRecordCreate(collectionsName).BindFunc(syncContent(deps.Content))
	app.OnRecordUpdate(collectionsName).BindFunc(syncContent(deps.Content))
	perHour := func(n int) *service.Limit { return &service.Limit{Requests: n, Window: time.Hour} }
	perMinute := func(n int) *service.Limit { return &service.Limit{Requests: n, Window: time.Minute} }
	routes := []service.Route{
		{Name: "collections.create", Fn: h.create, Limit: perMinute(25)},
		{Name: "collections.duplicate", Fn: h.duplicate, Limit: perMinute(25)},
		{Name: "collections.info", Fn: h.info},
		{Name: "collections.documents", Fn: h.documents},
		{Name: "collections.import", Fn: h.importCollection, Limit: perHour(10)},
		{Name: "collections.add_group", Fn: h.addGroup},
		{Name: "collections.remove_group", Fn: h.removeGroup},
		{Name: "collections.group_memberships", Fn: h.groupMemberships},
		{Name: "collections.add_user", Fn: h.addUser, Limit: perHour(100)},
		{Name: "collections.remove_user", Fn: h.removeUser},
		{Name: "collections.memberships", Fn: h.memberships},
		{Name: "collections.export", Fn: h.export, Limit: perHour(50), Role: policy.RoleMember},
		{Name: "collections.export_all", Fn: h.exportAll, Limit: perHour(5), Role: policy.RoleAdmin},
		{Name: "collections.update", Fn: h.update},
		{Name: "collections.list", Fn: h.list},
		{Name: "collections.delete", Fn: h.delete},
		{Name: "collections.archive", Fn: h.archive},
		{Name: "collections.restore", Fn: h.restore},
		{Name: "collections.move", Fn: h.move},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

type handlers struct {
	deps service.Deps
}

// --- helpers ---------------------------------------------------------------

// ReadReason reads a deprecation reason, trimmed.
func ReadReason(b api.Body, key string) (string, error) {
	reason, err := b.String(key)
	reason = strings.TrimSpace(reason)
	if err == nil && len([]rune(reason)) > maxReasonLength {
		err = api.ValidationError("%s: Too big: expected string to have <=%d characters", key, maxReasonLength)
	}
	return reason, err
}

// Load finds a live collection with the actor's memberships and authorizes
// the action on it. A missing collection is a 404 when rejectOnEmpty,
// otherwise the authorization error Outline's authorize() gives a null
// collection.
func Load(r *service.Request, app core.App, id, action string, rejectOnEmpty bool) (*policy.Collection, error) {
	rec, err := Find(app, id, false)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		if rejectOnEmpty {
			return nil, api.NotFoundError()
		}
		return nil, api.AuthorizationError()
	}
	c, err := policy.LoadCollection(app, r.Actor, rec)
	if err != nil {
		return nil, err
	}
	return c, authorize(r, action, c)
}

// UpdateDocuments changes the documents matching where in bulk, as the
// actor, without their hooks (Document.update with hooks: false).
func UpdateDocuments(r *service.Request, tx core.App, where dbx.Expression, params dbx.Params) error {
	params["lastModifiedById"] = r.Actor.ID()
	if _, ok := params["updatedAt"]; !ok {
		params["updatedAt"] = types.NowDateTime().String()
	}
	_, err := tx.DB().Update(documentsName, params, where).Execute()
	return err
}

// DeletePins removes the pins matching where, with their events
// (Pin.destroy with individualHooks).
func DeletePins(r *service.Request, tx core.App, where dbx.Expression) error {
	var pins []*core.Record
	if err := tx.RecordQuery("pins").AndWhere(where).All(&pins); err != nil {
		return err
	}
	for _, pin := range pins {
		if err := tx.DeleteWithContext(r.Audited(reqctx.EventOptions{}), pin); err != nil {
			return err
		}
	}
	return nil
}

func authorize(r *service.Request, action string, c *policy.Collection) error {
	if !policy.CanCollection(r.Actor, action, c) {
		return api.AuthorizationError()
	}
	return nil
}

// respond presents a collection with its policy.
func respond(r *service.Request, c *policy.Collection) error {
	data, err := r.Present.Collection(r.Ctx, c.Record, present.CollectionOptions{})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"data":     data,
		"policies": []policy.Policy{policy.CollectionPolicy(r.Actor, c)},
	})
}

// respondReloaded presents a collection whose memberships the request may
// have changed.
func respondReloaded(r *service.Request, rec *core.Record) error {
	c, err := policy.LoadCollection(r.E.App, r.Actor, rec)
	if err != nil {
		return err
	}
	return respond(r, c)
}

// readContent reads description and data, which are exclusive.
func readContent(b api.Body) (description string, data json.RawMessage, err error) {
	// Like refineBodyContent, a null counts as provided.
	if b.Has("description") && b.Has("data") {
		return "", nil, api.ValidationError("Only one of description or data may be provided")
	}
	if description, err = b.String("description"); err != nil {
		return
	}
	if len([]rune(description)) > maxDescriptionLength {
		err = api.ValidationError("description must be %d characters or less", maxDescriptionLength)
		return
	}
	if b.Set("data") {
		data = b["data"]
		if !content.IsDoc(data) {
			err = api.ValidationError("data: Invalid ProseMirror document")
		}
	}
	return
}

// readName reads the name key, which must be a string when it is sent
// (z.string()): null is refused rather than read as "". Callers validate
// the name they save with validateName.
func readName(b api.Body, required bool) (string, error) {
	if b.IsNull("name") {
		return "", api.ValidationError("name: Invalid input: expected string, received null")
	}
	if required {
		return b.Required("name")
	}
	return b.String("name")
}

// validateName is the Collection model's validation of name.
func validateName(name string) error {
	if urlRe.MatchString(name) {
		return api.ValidationError("Must not contain a URL")
	}
	if len([]rune(name)) > maxNameLength {
		return api.ValidationError("name must be %d characters or less", maxNameLength)
	}
	return nil
}

// ReadColor reads an optional hex color (ValidateColor).
func ReadColor(b api.Body) (string, error) {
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

// ReadOwnerIDs reads the optional ownerIds: at most maxOwners uuids.
func ReadOwnerIDs(b api.Body) ([]string, bool, error) {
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

// truncate cuts s to at most n characters.
func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// --- collections.create ----------------------------------------------------

func (h *handlers) create(r *service.Request, b api.Body) error {
	name, err := readName(b, true)
	if err != nil {
		return err
	}
	if err := validateName(name); err != nil {
		return err
	}
	color, err := ReadColor(b)
	if err != nil {
		return err
	}
	description, data, err := readContent(b)
	if err != nil {
		return err
	}
	permission, _, err := b.OneOf("permission", policy.Permissions...)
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
	ownerIDs, _, err := ReadOwnerIDs(b)
	if err != nil {
		return err
	}
	if !policy.CanCreateCollection(r.Actor) {
		return api.AuthorizationError()
	}
	fields, err := convertContent(r.Ctx, h.deps.Content, b, description, data)
	if err != nil {
		return err
	}

	var created *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := records.NewIn(tx, collectionsName)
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
		c.Load(fields)
		if commentingSet {
			c.Set("commenting", commenting)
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
		if err := ensureManager(r.Ctx, tx, c.Id, r.Actor.ID()); err != nil {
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
	return respondReloaded(r, created)
}

// setOwners validates and saves the collection's owners, records their
// events and gives the new owners the manage permission.
func (h *handlers) setOwners(r *service.Request, tx core.App, c *core.Record, ownerIDs []string) error {
	before := c.GetStringSlice("ownerIds")
	ids, err := ValidateOwners(tx, r.Actor, ownerIDs, before)
	if err != nil {
		return err
	}
	if SameSet(ids, before) {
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
	for _, opts := range OwnerEvents(before, after) {
		if err := h.recordEvent(r, tx, c, opts); err != nil {
			return err
		}
		if opts.Name == "add_owner" {
			added = append(added, opts.UserID)
		}
	}
	return GrantOwnerAccess(r.Ctx, tx, CollectionScope(c.Id), added, r.Actor.ID())
}

// recordEvent records an event on the collection without saving it.
func (h *handlers) recordEvent(r *service.Request, tx core.App, c *core.Record, opts reqctx.EventOptions) error {
	return events.Record(r.Audited(opts), tx, h.deps.Events, c, "update", nil)
}

// --- collections.duplicate -------------------------------------------------

func (h *handlers) duplicate(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	name, err := readName(b, false)
	if err != nil {
		return err
	}
	var duplicated *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := Load(r, tx, id, "duplicate", true)
		if err != nil {
			return err
		}
		if !b.Has("name") {
			name = c.GetString("name")
		}
		if err := validateName(name); err != nil {
			return err
		}
		d, err := records.NewIn(tx, collectionsName)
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
		if err := ensureManager(r.Ctx, tx, d.Id, r.Actor.ID()); err != nil {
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
	return respondReloaded(r, duplicated)
}

// --- collections.info and collections.documents ----------------------------

func (h *handlers) info(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	c, err := Load(r, r.E.App, id, "read", true)
	if err != nil {
		return err
	}
	return respond(r, c)
}

func (h *handlers) documents(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	c, err := Load(r, r.E.App, id, "readDocument", false)
	if err != nil {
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
	permission, _, err := b.OneOf("permission", policy.Permissions...)
	if err != nil {
		return err
	}
	attachmentID, err := b.UUID("attachmentId")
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
	app := r.E.App
	attachment, err := app.FindRecordById("attachments", attachmentID)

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
	imp, err := records.NewIn(app, "imports")
	if err != nil {
		return err
	}
	imp.Load(map[string]any{
		"name":        truncate(attachment.GetString("name"), maxImportNameLength),
		"service":     integration,
		"state":       "created",
		"input":       []any{input},
		"scratch":     map[string]any{"storageKey": attachment.GetString("key")},
		"createdById": r.Actor.ID(),
		"teamId":      r.Actor.TeamID(),
	})
	if err := app.SaveWithContext(r.Audited(reqctx.EventOptions{}), imp); err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// --- memberships -----------------------------------------------------------

func (h *handlers) addUser(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	userID, err := b.UUID("userId")
	if err != nil {
		return err
	}
	permission, _, err := b.OneOf("permission", policy.Permissions...)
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

	var (
		c       *policy.Collection
		user, m *core.Record
		before  []string
	)
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		var err error
		if c, err = Load(r, tx, id, "manageUsers", false); err != nil {
			return err
		}
		if user, err = FindTeamUser(tx, r.Actor, userID); err != nil {
			return err
		}
		before = c.GetStringSlice("ownerIds")

		if owner {
			if err := authorize(r, "manageOwners", c); err != nil {
				return err
			}
			if slices.Contains(before, userID) {
				err = GrantOwnerAccess(r.Ctx, tx, CollectionScope(c.Id), []string{userID}, r.Actor.ID())
			} else {
				err = h.setOwners(r, tx, c.Record, append(slices.Clone(before), userID))
			}
			if err != nil {
				return err
			}
			m, err = FindMembership(tx, UserMember, CollectionScope(c.Id), userID)
			return err
		}
		if m, err = SaveMembership(r.Ctx, tx, UserMember, CollectionScope(c.Id), userID, permission, UserDefaultPermission(user), r.Actor.ID(), nil); err != nil {
			return err
		}

		// Owners must be able to manage the collection, so other access
		// removes the ownership.
		if ownerSet || m.GetString("permission") != policy.PermissionAdmin {
			return h.removeOwner(r, tx, c.Record, userID)
		}
		return nil
	})
	if err != nil {
		return err
	}
	collections := []any{}
	if owner || !SameSet(before, c.GetStringSlice("ownerIds")) {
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
}

// removeOwner removes a user from the collection's owners, keeping their
// access.
func (h *handlers) removeOwner(r *service.Request, tx core.App, c *core.Record, userID string) error {
	before := c.GetStringSlice("ownerIds")
	after := slices.DeleteFunc(slices.Clone(before), func(id string) bool { return id == userID })
	return h.setOwners(r, tx, c, after)
}

// FindTeamUser finds a user the actor may read: one of their workspace.
// Deleted users are not found, as User.findByPk is paranoid.
func FindTeamUser(app core.App, actor *policy.Actor, id string) (*core.Record, error) {
	user, err := app.FindRecordById("users", id)
	if err != nil || user.GetString("teamId") != actor.TeamID() || !user.GetDateTime("deletedAt").IsZero() {
		return nil, api.AuthorizationError()
	}
	return user, nil
}

func (h *handlers) removeUser(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	userID, err := b.UUID("userId")
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := Load(r, tx, id, "manageUsers", false)
		if err != nil {
			return err
		}
		if _, err := FindTeamUser(tx, r.Actor, userID); err != nil {
			return err
		}
		m, err := FindMembership(tx, UserMember, CollectionScope(c.Id), userID)
		if err != nil {
			return err
		}
		if m == nil {
			return api.InvalidRequestError("User is not a collection member")
		}
		if m.GetString("permission") == policy.PermissionAdmin {
			if err := checkLastManager(tx, UserMember, c.Id); err != nil {
				return err
			}
		}
		if err := DeleteMembership(r.Ctx, tx, UserMember, CollectionScope(c.Id), m); err != nil {
			return err
		}
		return h.removeOwner(r, tx, c.Record, userID)
	})
	if err != nil {
		return err
	}
	h.deps.Disconnect(r, []string{userID})
	return api.OK(r.E, map[string]any{"success": true})
}

func (h *handlers) memberships(r *service.Request, b api.Body) error {
	return h.listMemberships(r, b, ListUserMemberships)
}

func (h *handlers) groupMemberships(r *service.Request, b api.Body) error {
	return h.listMemberships(r, b, ListGroupMemberships)
}

// listMemberships answers a memberships endpoint for a collection the actor
// can read. collections.* pages always count, unlike documents.*.
func (h *handlers) listMemberships(r *service.Request, b api.Body, list func(*service.Request, MembershipQuery, dbx.HashExp, bool) error) error {
	q, err := ReadMembershipQuery(r, b)
	if err != nil {
		return err
	}
	c, err := Load(r, r.E.App, q.ID, "read", false)
	if err != nil {
		return err
	}
	return list(r, q, dbx.HashExp{"outlineCollectionId": c.Id}, false)
}

func (h *handlers) addGroup(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	groupID, err := b.UUID("groupId")
	if err != nil {
		return err
	}
	permission, _, err := b.OneOf("permission", policy.Permissions...)
	if err != nil {
		return err
	}
	var m *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := Load(r, tx, id, "manageUsers", false)
		if err != nil {
			return err
		}
		if _, err := FindTeamGroup(tx, r.Actor, groupID); err != nil {
			return err
		}
		m, err = SaveMembership(r.Ctx, tx, GroupMember, CollectionScope(c.Id), groupID, permission, policy.PermissionReadWrite, r.Actor.ID(), nil)
		return err
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"data": map[string]any{
		"groupMemberships": []any{present.GroupMembership(m)},
	}})
}

// FindTeamGroup finds a group the actor may read: one of their workspace.
func FindTeamGroup(app core.App, actor *policy.Actor, id string) (*core.Record, error) {
	group, err := app.FindRecordById("groups", id)
	if err != nil || group.GetString("teamId") != actor.TeamID() || !group.GetDateTime("deletedAt").IsZero() {
		return nil, api.AuthorizationError()
	}
	return group, nil
}

func (h *handlers) removeGroup(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	groupID, err := b.UUID("groupId")
	if err != nil {
		return err
	}
	var members []string
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := Load(r, tx, id, "manageUsers", false)
		if err != nil {
			return err
		}
		if _, err := FindTeamGroup(tx, r.Actor, groupID); err != nil {
			return err
		}
		m, err := FindMembership(tx, GroupMember, CollectionScope(c.Id), groupID)
		if err != nil {
			return err
		}
		if m == nil {
			return api.InvalidRequestError("This group is not a part of the collection")
		}
		if m.GetString("permission") == policy.PermissionAdmin {
			if err := checkLastManager(tx, GroupMember, c.Id); err != nil {
				return err
			}
		}
		if err := DeleteMembership(r.Ctx, tx, GroupMember, CollectionScope(c.Id), m); err != nil {
			return err
		}
		members, err = GroupUserIDs(tx, groupID)
		return err
	})
	if err != nil {
		return err
	}
	h.deps.Disconnect(r, members)
	return api.OK(r.E, map[string]any{"success": true})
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
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	format, includeAttachments, err := readExportOptions(b)
	if err != nil {
		return err
	}
	c, err := Load(r, r.E.App, id, "export", false)
	if err != nil {
		return err
	}
	options := map[string]any{"includePrivate": true}
	if owner := c.GetString("ownerId"); owner != "" {
		options["personalOwnerId"] = owner
	}
	return h.createExport(r, c.Record, c.GetString("name"), format, includeAttachments, options)
}

func (h *handlers) exportAll(r *service.Request, b api.Body) error {
	format, includeAttachments, err := readExportOptions(b)
	if err != nil {
		return err
	}
	includePrivate, err := b.Bool("includePrivate", true)
	if err != nil {
		return err
	}
	return h.createExport(r, nil, r.Actor.Team.GetString("name"), format, includeAttachments, map[string]any{"includePrivate": includePrivate})
}

// createExport exports a collection, or the workspace when c is nil.
func (h *handlers) createExport(r *service.Request, c *core.Record, name, format string, includeAttachments bool, options map[string]any) error {
	options["includeAttachments"] = includeAttachments
	source := ExportSource{Name: name, IncludeAttachments: &includeAttachments, Options: options}
	if c != nil {
		source.CollectionID = c.Id
	}
	return CreateExport(r, format, source)
}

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
	op, err := records.NewIn(app, "file_operations")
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
	presented := source.Name
	if source.CollectionID == "" && source.DocumentID == "" {
		presented = path.Base(op.GetString("key"))
	}
	return api.OK(r.E, map[string]any{
		"success": true,
		"data":    map[string]any{"fileOperation": presentFileOperation(op, presented, r.Actor.User)},
	})
}

// exportKey is FileOperation.getExportKey.
func exportKey(name, teamID, format string) string {
	// The name is one segment of the key, so a "/" in it must not add a
	// directory. SanitizeKey sanitizes the rest of it as the file name.
	fileName := strings.ReplaceAll(truncate(name, 100), "/", "") + "-export." + strings.Replace(format, "outline-", "", 1) + ".zip"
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
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	reason, err := ReadReason(b, "deprecatedReason")
	if err != nil {
		return err
	}
	name, err := readName(b, false)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if b.Has("name") {
		if err := validateName(name); err != nil {
			return err
		}
	}
	description, data, err := readContent(b)
	if err != nil {
		return err
	}
	color, err := ReadColor(b)
	if err != nil {
		return err
	}
	icon, err := b.String("icon")
	if err != nil {
		return err
	}
	permission, _, err := b.OneOf("permission", policy.Permissions...)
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
	ownerIDs, ownersSet, err := ReadOwnerIDs(b)
	if err != nil {
		return err
	}
	reasonSet := b.Has("deprecatedReason")

	// "id" is required, so the reason is the only change when it is the
	// only other key.
	onlyReason := reasonSet && len(b) == 2
	contentFields, err := convertContent(r.Ctx, h.deps.Content, b, description, data)
	if err != nil {
		return err
	}

	var updated *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		action := "update"
		if onlyReason {
			action = "updateDeprecatedReason"
		}
		c, err := Load(r, tx, id, action, false)
		if err != nil {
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
			if err := ensureManager(r.Ctx, tx, c.Id, r.Actor.ID()); err != nil {
				return err
			}
		}

		before := c.GetStringSlice("ownerIds")
		if ownersSet {
			ids, err := ValidateOwners(tx, r.Actor, ownerIDs, before)
			if err != nil {
				return err
			}
			if !SameSet(ids, before) {
				c.Set("ownerIds", ids)
			}
		}

		if c.IsPersonal() {
			if b.Has("name") && name != c.GetString("name") {
				return api.ValidationError("A personal collection cannot be renamed")
			}
			if b.Set("permission") {
				return api.ValidationError("A personal collection must stay private")
			}
		}
		if b.Has("name") {
			c.Set("name", name)
		}
		c.Load(contentFields)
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
	return respondReloaded(r, updated)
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
		Values:    policy.Permissions,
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
		conds = append(conds, filter.Where(combined, listFilters))
	}

	// Admins can restore any archived collection, private ones included, so
	// they see all of them listed.
	if r.Actor.IsAdmin() && (includeListOnly || targetsArchived) {
		conds = append(conds, dbx.HashExp{"teamId": r.Actor.TeamID()},
			dbx.NewExp("(ownerId = '' OR ownerId = {:user})", dbx.Params{"user": r.Actor.ID()}))
	} else {
		conds = append(conds, policy.AccessibleCollections(r.Actor, false))
	}

	app := r.E.App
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

// liveDocuments selects the collection's documents that are neither
// archived nor deleted.
func liveDocuments(c *core.Record) dbx.HashExp {
	return dbx.HashExp{"teamId": c.GetString("teamId"), "outlineCollectionId": c.Id, "archivedAt": "", "deletedAt": ""}
}

func (h *handlers) delete(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	reason, err := ReadReason(b, "reason")
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := Load(r, tx, id, "delete", false)
		if err != nil {
			return err
		}
		if b.Has("reason") {
			c.Set("deprecatedReason", reason)
		}
		if err := lastCollectionCheck(tx, c.GetString("teamId")); err != nil {
			return err
		}
		if err := deleteDocuments(r, tx, c.Record); err != nil {
			return err
		}
		c.Set("deletedAt", types.NowDateTime())
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "delete"}), c.Record)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// deleteDocuments soft-deletes the collection's documents that are not
// archived, and removes the pins of the published ones
// (Collection.deleteDocuments).
func deleteDocuments(r *service.Request, tx core.App, c *core.Record) error {
	err := DeletePins(r, tx, dbx.NewExp(`[[documentId]] IN (
		SELECT id FROM documents WHERE outlineCollectionId = {:collection}
		AND archivedAt = '' AND deletedAt = '' AND publishedAt != ''
	)`, dbx.Params{"collection": c.Id}))
	if err != nil {
		return err
	}
	stamp := types.NowDateTime().String()
	return UpdateDocuments(r, tx, liveDocuments(c), dbx.Params{"deletedById": r.Actor.ID(), "deletedAt": stamp, "updatedAt": stamp})
}

func (h *handlers) archive(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	reason, err := ReadReason(b, "reason")
	if err != nil {
		return err
	}
	var c *policy.Collection
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if c, err = Load(r, tx, id, "archive", true); err != nil {
			return err
		}
		if b.Has("reason") {
			c.Set("deprecatedReason", reason)
		}
		archivedAt := types.NowDateTime().String()

		// The documents are selected before the collection is archived.
		if err := UpdateDocuments(r, tx, liveDocuments(c.Record), dbx.Params{"archivedAt": archivedAt, "updatedAt": archivedAt}); err != nil {
			return err
		}
		c.Set("archivedAt", archivedAt)
		c.Set("archivedById", r.Actor.ID())
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "archive"}), c.Record)
	})
	if err != nil {
		return err
	}
	return respond(r, c)
}

func (h *handlers) restore(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	var c *policy.Collection
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if c, err = Load(r, tx, id, "restore", true); err != nil {
			return err
		}

		// Documents archived with the collection come back with it.
		archivedWith := dbx.HashExp{"teamId": r.Actor.TeamID(), "outlineCollectionId": c.Id, "archivedAt": c.GetString("archivedAt"), "deletedAt": ""}
		if err := UpdateDocuments(r, tx, archivedWith, dbx.Params{"archivedAt": "", "deprecatedReason": ""}); err != nil {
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
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "restore"}), c.Record)
	})
	if err != nil {
		return err
	}
	return respond(r, c)
}

func (h *handlers) move(r *service.Request, b api.Body) error {
	id, err := b.ID("id")
	if err != nil {
		return err
	}
	index, err := readIndex(b, true)
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := Load(r, tx, id, "move", false)
		if err != nil {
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
