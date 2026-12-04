// Package groups ports the groups.* and groupMemberships.* endpoints
// (server/routes/api/groups, server/routes/api/groupMemberships) and the
// Group and GroupUser model hooks.
//
// A group is soft deleted (deletedAt), as Group is paranoid in Outline; its
// memberships stay, and policies ignore the memberships of deleted groups.
// Group members (group_users) carry a group permission, admin or member,
// which lets admins of the group manage it without being workspace admins.
// Groups synced from an authentication provider (external_groups) keep their
// name, description and members as the provider reports them.
//
// Events keep Outline's names: groups.create, groups.update and
// groups.delete for groups, and groups.add_user, groups.remove_user and
// groups.update (a member's permission) for members, all with the group's
// id as modelId. Adding, removing and deleting disconnect the affected users
// from collaboration after the commit, as CollaborationAuthorizationProcessor
// does.
package groups

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

const (
	groupsName  = "groups"
	membersName = "group_users"

	// maxNameLength and maxDescriptionLength are GroupValidation's.
	maxNameLength        = 255
	maxDescriptionLength = 2000

	// maxAvatarDisplay is MAX_AVATAR_DISPLAY: the members groups.list
	// returns for each group.
	maxAvatarDisplay = 6
)

var (
	colorRe = regexp.MustCompile(`(?i)(^#[0-9A-F]{6}$)|(^#[0-9A-F]{3}$)`)

	// urlRe is containsUrl, which NotContainsUrl rejects in names. The
	// negated class is JavaScript's \s, which also covers Unicode spaces;
	// Go's \s is ASCII only.
	urlRe = regexp.MustCompile(`(www\.|file:|http:|https:)[^\t\n\v\f\r \x{00a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]+\w`)

	errSynced = api.ValidationError("This group is managed by an external provider and its membership cannot be modified")
)

// Audited are the collections the endpoints write with audit events. Pass
// them to events.Register once, with the app's other audited collections.
var Audited = []string{groupsName, membersName}

// Register binds the groups.* and groupMemberships.* endpoints and the
// model hooks. deps must have its defaults filled (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps) {
	h := &handlers{deps: deps}
	app.OnRecordValidate(groupsName).BindFunc(validateGroup)
	app.OnRecordCreate(membersName).BindFunc(touchGroup)
	app.OnRecordDelete(membersName).BindFunc(touchGroup)
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, []service.Route{
			{Name: "groups.list", Fn: h.list, Paginate: true},
			{Name: "groups.info", Fn: h.info},
			{Name: "groups.create", Fn: h.create, Limit: &service.Limit{Requests: 10, Window: time.Minute}},
			{Name: "groups.update", Fn: h.update},
			{Name: "groups.delete", Fn: h.delete},
			{Name: "groups.deleteAll", Fn: h.deleteAll, Role: policy.RoleAdmin},
			{Name: "groups.memberships", Fn: h.memberships, Paginate: true},
			{Name: "groups.add_user", Fn: h.addUser},
			{Name: "groups.remove_user", Fn: h.removeUser},
			{Name: "groups.update_user", Fn: h.updateUser},
			{Name: "groupMemberships.list", Fn: h.groupMemberships, Paginate: true},
		})
		return se.Next()
	})
}

type handlers struct{ deps service.Deps }

// --- model hooks -----------------------------------------------------------

// validateGroup is the Group model's validation: name and description
// lengths, no URL in the name, a hex color, and a name unique in the
// workspace ignoring case among groups with the same externalId
// (isUniqueNameInTeam).
//
// As in Sequelize, the attribute checks run on a new group and on the
// attributes a save changes, so a group stored before a check existed can
// still be updated and deleted; the name check runs on every save, as a
// model validator does.
func validateGroup(e *core.RecordEvent) error {
	g := e.Record
	orig := g.Original()
	changed := func(field string) bool {
		return g.IsNew() || g.GetString(field) != orig.GetString(field)
	}
	name := g.GetString("name")
	switch {
	case changed("name") && len([]rune(name)) > maxNameLength:
		return api.ValidationError("name must be %d characters or less", maxNameLength)
	case changed("name") && urlRe.MatchString(name):
		return api.ValidationError("Must not contain a URL")
	case changed("description") && len([]rune(g.GetString("description"))) > maxDescriptionLength:
		return api.ValidationError("description must be %d characters or less", maxDescriptionLength)
	case changed("color") && g.GetString("color") != "" && !colorRe.MatchString(g.GetString("color")):
		return api.ValidationError("color: Must be a hex value (please use format #FFFFFF)")
	}

	// A deleted group no longer holds its name.
	if !g.GetDateTime("deletedAt").IsZero() {
		return e.Next()
	}

	// SQLite's lower() folds ASCII only, so names are compared here with
	// Unicode lowercasing, as Postgres's lower() does. Lowercasing keeps the
	// number of characters, which narrows the candidates.
	var names []string
	err := e.App.DB().Select("name").From(groupsName).
		Where(dbx.HashExp{"teamId": g.GetString("teamId"), "externalId": g.GetString("externalId"), "deletedAt": ""}).
		AndWhere(dbx.Not(dbx.HashExp{"id": g.Id})).
		AndWhere(dbx.NewExp("length(name) = {:length}", dbx.Params{"length": utf8.RuneCountInString(name)})).
		Column(&names)
	if err != nil {
		return err
	}
	folded := strings.ToLower(name)
	for _, n := range names {
		if strings.ToLower(n) == folded {
			return api.ValidationError("The name of this group is already in use (isUniqueNameInTeam)")
		}
	}
	return e.Next()
}

// touchGroup updates the group's updatedAt when a member joins or leaves,
// in the same transaction and without an event (GroupUser.touchGroup).
func touchGroup(e *core.RecordEvent) error {
	if err := e.Next(); err != nil {
		return err
	}
	_, err := e.App.DB().Update(groupsName,
		dbx.Params{"updatedAt": types.NowDateTime().String()},
		dbx.HashExp{"id": e.Record.GetString("groupId")}).Execute()
	return err
}

// --- shared helpers --------------------------------------------------------

// find returns a group that is not deleted, or nil.
func find(app core.App, id string) (*core.Record, error) {
	return records.FindByPk(app, groupsName, id, false)
}

// load finds a group and authorizes the action on it. A missing group is an
// authorization error, as authorize(user, action, null) is.
func load(r *service.Request, app core.App, id, action string) (*policy.Group, error) {
	rec, err := find(app, id)
	if err != nil {
		return nil, err
	}
	return authorize(r, app, rec, action)
}

func authorize(r *service.Request, app core.App, rec *core.Record, action string) (*policy.Group, error) {
	g, err := policy.LoadGroup(app, r.Actor, rec)
	if err != nil {
		return nil, err
	}
	if !policy.CanGroup(r.Actor, action, g) {
		return nil, api.AuthorizationError()
	}
	return g, nil
}

// presentByID is presentGroup for a group read again after a change, such
// as a member joining, which touches its updatedAt.
func presentByID(app core.App, id string) (any, error) {
	g, err := app.FindRecordById(groupsName, id)
	if err != nil {
		return nil, err
	}
	out, err := present.Groups(app, []*core.Record{g})
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// respond answers with a group and its policy.
func respond(r *service.Request, g *policy.Group) error {
	data, err := present.Groups(r.E.App, []*core.Record{g.Record})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"data":     data[0],
		"policies": policy.GroupPolicies(r.Actor, []*policy.Group{g}),
	})
}

// readString reads an optional string key, which must not be null
// (z.string().optional()).
func readString(b api.Body, key string) (string, bool, error) {
	if b.IsNull(key) {
		return "", false, api.ValidationError("%s: Invalid input: expected string, received null", key)
	}
	return api.Get[string](b, key)
}

// containsText is QueryHelper.likeContains with iLike: lower() folds
// ASCII, as SQLite's LIKE would, without escaping its wildcards.
func containsText(column, query string) dbx.Expression {
	return dbx.NewExp("instr(lower("+column+"), lower({:query})) > 0", dbx.Params{"query": query})
}

// deleteGroup soft deletes a group with a groups.delete event, and returns
// its members, whose collaboration connections close after the commit.
func deleteGroup(r *service.Request, tx core.App, g *core.Record) ([]string, error) {
	members, err := collections.GroupUserIDs(tx, g.Id)
	if err != nil {
		return nil, err
	}
	g.Set("deletedAt", types.NowDateTime())
	return members, tx.WithContext(r.Audited(reqctx.EventOptions{Name: "delete"})).Save(g)
}

// --- groups.list -----------------------------------------------------------

// sortable are Group's attributes, which groups.list sorts by, with
// "source"; nullable ones sort like Postgres's NULLs.
var sortable = map[string]bool{
	"id": false, "name": false, "teamId": false, "createdById": false, "createdAt": false,
	"updatedAt": false, "disableMentions": false,
	"description": true, "icon": true, "color": true, "externalId": true, "deletedAt": true,
}

func (h *handlers) list(r *service.Request, b api.Body) error {
	if !policy.CanListGroups(r.Actor) {
		return api.AuthorizationError()
	}
	page := r.Page
	sort, err := b.String("sort")
	if err != nil {
		return err
	}

	// prefault("updatedAt") applies only when sort is not sent: an empty
	// string is an invalid sort parameter.
	if !b.Set("sort") {
		sort = "updatedAt"
	}
	if _, ok := sortable[sort]; !ok && sort != "source" {
		return api.ValidationError("sort: Invalid sort parameter")
	}
	direction, err := b.String("direction")
	if err != nil {
		return err
	}
	if direction != "ASC" {
		direction = "DESC"
	}
	userID, err := b.OptionalUUID("userId")
	if err != nil {
		return err
	}
	query, err := b.String("query")
	if err != nil {
		return err
	}
	externalID, err := b.String("externalId")
	if err != nil {
		return err
	}
	name, err := b.String("name")
	if err != nil {
		return err
	}
	source, err := b.String("source")
	if err != nil {
		return err
	}

	where := []dbx.Expression{dbx.HashExp{"g.teamId": r.Actor.TeamID(), "g.deletedAt": ""}}
	switch {
	case name != "":
		where = append(where, dbx.HashExp{"g.name": name})
	case query != "":
		where = append(where, containsText("g.name", query))
	}
	if externalID != "" {
		where = append(where, dbx.HashExp{"g.externalId": externalID})
	}
	if userID != "" {
		where = append(where, dbx.NewExp("g.id IN (SELECT groupId FROM group_users WHERE userId = {:member})",
			dbx.Params{"member": userID}))
	}
	if source != "" {
		synced := `SELECT eg.groupId FROM external_groups eg WHERE eg.teamId = {:sourceTeam} AND eg.groupId != ''`
		params := dbx.Params{"sourceTeam": r.Actor.TeamID()}
		op := "NOT IN"
		if source != "manual" {
			synced = `SELECT eg.groupId FROM external_groups eg
				JOIN authentication_providers ap ON ap.id = eg.authenticationProviderId AND ap.name = {:source}
				WHERE eg.teamId = {:sourceTeam} AND eg.groupId != ''`
			params["source"] = source
			op = "IN"
		}
		where = append(where, dbx.NewExp("g.id "+op+" ("+synced+")", params))
	}
	cond := dbx.And(where...)

	var groups []*core.Record
	q := r.E.App.RecordQuery(groupsName).Select("g.*").From(groupsName + " g").AndWhere(cond).
		Offset(int64(page.Offset)).Limit(int64(page.Limit))
	for _, o := range listOrder(sort, direction) {
		q = q.AndOrderBy(o)
	}
	if err := q.All(&groups); err != nil {
		return err
	}
	var total int
	if err := r.E.App.DB().Select("count(*)").From(groupsName + " g").Where(cond).Row(&total); err != nil {
		return err
	}

	gs, err := policy.LoadGroups(r.E.App, r.Actor, groups)
	if err != nil {
		return err
	}
	data, err := present.Groups(r.E.App, groups)
	if err != nil {
		return err
	}
	members, err := avatarMembers(r.E.App, groups)
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"pagination": page.Page(total),
		"data": map[string]any{
			"groups": data,

			// Deprecated in Outline, kept for the web app.
			"groupMemberships": members,
		},
		"policies": policy.GroupPolicies(r.Actor, gs),
	})
}

// listOrder is ORDER BY for groups.list, with Postgres's NULL order (NULLs
// last ascending, first descending) for nullable columns. "source" sorts by
// the name of the provider a group is synced from.
func listOrder(sort, direction string) []string {
	col := "[[g." + sort + "]]"
	if sort == "source" {
		col = `IFNULL((SELECT ap.name FROM external_groups eg
			JOIN authentication_providers ap ON ap.id = eg.authenticationProviderId
			WHERE eg.groupId = g.id ORDER BY eg.createdAt LIMIT 1), '')`
	}
	switch {
	case sort == "name":
		return []string{col + " COLLATE NOCASE " + direction}
	case sort == "source" || sortable[sort]:
		return []string{col + " = '' " + direction, col + " " + direction}
	}
	return []string{col + " " + direction}
}

// avatarMembers returns up to maxAvatarDisplay members of each group, admins
// first, with their users, as presentGroupUser.
func avatarMembers(app core.App, groups []*core.Record) ([]any, error) {
	out := []any{}
	if len(groups) == 0 {
		return out, nil
	}

	// Members ranked within their group, admins first; the first
	// maxAvatarDisplay of each are shown.
	params := dbx.Params{"max": maxAvatarDisplay}
	in := make([]string, len(groups))
	for i, g := range groups {
		key := fmt.Sprintf("g%d", i)
		params[key] = g.Id
		in[i] = "{:" + key + "}"
	}
	ranked := `(SELECT gu2.id, ROW_NUMBER() OVER (
			PARTITION BY gu2.groupId ORDER BY gu2.permission, gu2.createdAt, gu2.id) AS n
		FROM group_users gu2 JOIN users u2 ON u2.id = gu2.userId AND u2.deletedAt = ''
		WHERE gu2.groupId IN (` + strings.Join(in, ", ") + `)) ranked`
	var members []*core.Record
	err := app.RecordQuery(membersName).Select("gu.*").From(membersName+" gu").
		InnerJoin(ranked, dbx.NewExp("ranked.id = gu.id AND ranked.n <= {:max}", params)).
		OrderBy("gu.permission", "gu.createdAt", "gu.id").
		All(&members)
	if err != nil {
		return nil, err
	}
	users, err := present.ByID(app, "users", fieldValues(members, "userId"))
	if err != nil {
		return nil, err
	}
	byGroup := map[string][]*core.Record{}
	for _, m := range members {
		byGroup[m.GetString("groupId")] = append(byGroup[m.GetString("groupId")], m)
	}
	for _, g := range groups {
		for _, m := range byGroup[g.Id] {
			out = append(out, present.GroupUser(m, users[m.GetString("userId")], nil))
		}
	}
	return out, nil
}

func fieldValues(recs []*core.Record, field string) []string {
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i] = r.GetString(field)
	}
	return out
}

// --- groups.info -----------------------------------------------------------

func (h *handlers) info(r *service.Request, b api.Body) error {
	id, err := b.OptionalUUID("id")
	if err != nil {
		return err
	}
	externalID, err := b.String("externalId")
	if err != nil {
		return err
	}
	var rec *core.Record
	switch {
	case id != "":
		rec, err = find(r.E.App, id)
	case externalID != "":
		var recs []*core.Record
		recs, err = r.E.App.FindRecordsByFilter(groupsName,
			"teamId = {:team} && externalId = {:externalId} && deletedAt = ''", "", 1, 0,
			dbx.Params{"team": r.Actor.TeamID(), "externalId": externalID})
		if len(recs) > 0 {
			rec = recs[0]
		}
	}
	if err != nil {
		return err
	}
	g, err := authorize(r, r.E.App, rec, "read")
	if err != nil {
		return err
	}
	return respond(r, g)
}

// --- groups.create ---------------------------------------------------------

func (h *handlers) create(r *service.Request, b api.Body) error {
	name, err := b.Required("name")
	if err != nil {
		return err
	}
	description, _, err := readString(b, "description")
	if err != nil {
		return err
	}
	icon, err := b.Icon("icon")
	if err != nil {
		return err
	}
	color, err := collections.ReadColor(b)
	if err != nil {
		return err
	}
	externalID, _, err := readString(b, "externalId")
	if err != nil {
		return err
	}
	disableMentions, err := b.Bool("disableMentions", false)
	if err != nil {
		return err
	}
	if !policy.CanCreateGroup(r.Actor) {
		return api.AuthorizationError()
	}
	g, err := records.NewIn(r.E.App, groupsName)
	if err != nil {
		return err
	}
	g.Load(map[string]any{
		"name":            name,
		"description":     description,
		"icon":            icon,
		"color":           color,
		"externalId":      externalID,
		"disableMentions": disableMentions,
		"teamId":          r.Actor.TeamID(),
		"createdById":     r.Actor.ID(),
	})
	if err := r.E.App.WithContext(r.Audited(reqctx.EventOptions{})).Save(g); err != nil {
		return err
	}
	return respond(r, &policy.Group{Record: g})
}

// --- groups.update ---------------------------------------------------------

func (h *handlers) update(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	fields := map[string]any{}
	for _, key := range []string{"name", "description", "externalId"} {
		v, ok, err := readString(b, key)
		if err != nil {
			return err
		}
		if ok {
			fields[key] = v
		}
	}
	if b.Has("icon") {
		if fields["icon"], err = b.Icon("icon"); err != nil {
			return err
		}
	}
	if b.Has("color") {
		if fields["color"], err = collections.ReadColor(b); err != nil {
			return err
		}
	}
	if b.Set("disableMentions") {
		if fields["disableMentions"], err = b.Bool("disableMentions", false); err != nil {
			return err
		}
	}

	var g *policy.Group
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		var err error
		g, err = load(r, tx, id, "update")
		if err != nil {
			return err
		}
		if g.Synced {
			if name, ok := fields["name"]; ok && name != g.GetString("name") {
				return api.ValidationError("The name of a group synced from an external provider cannot be changed")
			}
			if desc, ok := fields["description"]; ok && desc != g.GetString("description") {
				return api.ValidationError("The description of a group synced from an external provider cannot be changed")
			}
		}
		g.Load(fields)

		// Like Sequelize, an update that changes nothing is not saved and
		// records no event.
		if !records.Changed(g.Record) {
			return nil
		}
		return tx.WithContext(r.Audited(reqctx.EventOptions{})).Save(g.Record)
	})
	if err != nil {
		return err
	}
	return respond(r, g)
}

// --- groups.delete and deleteAll -------------------------------------------

func (h *handlers) delete(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	var members []string
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		g, err := load(r, tx, id, "delete")
		if err != nil {
			return err
		}
		members, err = deleteGroup(r, tx, g.Record)
		return err
	})
	if err != nil {
		return err
	}
	h.deps.Disconnect(r, members)
	return api.OK(r.E, map[string]any{"success": true})
}

// deleteAll deletes the groups synced from an authentication provider, each
// with its own groups.delete event, which revokes the access its members
// were granted.
func (h *handlers) deleteAll(r *service.Request, b api.Body) error {
	providerID, err := b.UUID("authenticationProviderId")
	if err != nil {
		return err
	}
	var members []string
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		// "update" on AuthenticationProvider: a workspace admin.
		provider, err := tx.FindRecordById("authentication_providers", providerID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if provider == nil || provider.GetString("teamId") != r.Actor.TeamID() || !r.Actor.IsAdmin() {
			return api.AuthorizationError()
		}
		var groups []*core.Record
		err = tx.RecordQuery(groupsName).
			Where(dbx.NewExp(`id IN (SELECT groupId FROM external_groups
				WHERE authenticationProviderId = {:provider} AND teamId = {:team} AND groupId != '')`,
				dbx.Params{"provider": providerID, "team": r.Actor.TeamID()})).
			AndWhere(dbx.HashExp{"teamId": r.Actor.TeamID(), "deletedAt": ""}).
			All(&groups)
		if err != nil {
			return err
		}
		for _, g := range groups {
			ids, err := deleteGroup(r, tx, g)
			if err != nil {
				return err
			}
			members = append(members, ids...)
		}
		return nil
	})
	if err != nil {
		return err
	}
	h.deps.Disconnect(r, list.ToUniqueStringSlice(members))
	return api.OK(r.E, map[string]any{"success": true})
}
