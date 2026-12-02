package policy

import (
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
)

// Roles, permissions and preferences, as in shared/types.
const (
	RoleAdmin  = "admin"
	RoleMember = "member"
	RoleViewer = "viewer"
	RoleGuest  = "guest"

	PermissionRead      = "read"
	PermissionReadWrite = "read_write"
	PermissionAdmin     = "admin"

	CommentingNone     = "none"
	CommentingMembers  = "members"
	CommentingEveryone = "everyone"

	FeatureDocumentOwners = "documentOwners"
	// FeatureAuditLog is not on the Community plan.
	FeatureAuditLog = "auditLog"
)

// roleRanks orders the roles, as UserRoleHelper.
var roleRanks = map[string]int{RoleGuest: 0, RoleViewer: 1, RoleMember: 2, RoleAdmin: 3}

// RoleAtLeast reports whether role is min or higher
// (!UserRoleHelper.isRoleLower).
func RoleAtLeast(role, min string) bool {
	return roleRanks[role] >= roleRanks[min]
}

// teamPreferenceDefaults are the TeamPreferenceDefaults the policies read.
var teamPreferenceDefaults = map[string]any{
	"personalDocs":            true,
	"viewersCanExport":        true,
	"commenting":              CommentingMembers,
	"membersCanDeleteAccount": true,
	"emailDisplay":            "members",
}

// communityFeatures are the features of the Community plan, the plan every
// team is on in a self-hosted Outline (Team.plan, PlanHelper.features).
var communityFeatures = map[string]bool{FeatureDocumentOwners: true}

// Actor is the user a policy is checked for, with their workspace.
type Actor struct {
	User *core.Record
	Team *core.Record

	// prefs caches the team's preferences, read on first use.
	prefs map[string]any
}

// NewActor returns the actor for a workspace user and their workspace.
func NewActor(user, team *core.Record) *Actor { return &Actor{User: user, Team: team} }

func (a *Actor) ID() string     { return a.User.Id }
func (a *Actor) TeamID() string { return a.User.GetString("teamId") }
func (a *Actor) role() string   { return a.User.GetString("role") }

func (a *Actor) IsAdmin() bool  { return a.role() == RoleAdmin }
func (a *Actor) IsViewer() bool { return a.role() == RoleViewer }
func (a *Actor) IsGuest() bool  { return a.role() == RoleGuest }

// Preference is Team.getPreference.
func (a *Actor) Preference(key string) any {
	if a.prefs == nil {
		a.prefs = map[string]any{}
		if a.Team != nil {
			_ = a.Team.UnmarshalJSONField("preferences", &a.prefs)
		}
	}
	if v := a.prefs[key]; v != nil {
		return v
	}
	return teamPreferenceDefaults[key]
}

// Entitled is teamHasEntitlement for the actor's team.
func (a *Actor) Entitled(feature string) bool { return a.Team != nil && communityFeatures[feature] }

// Membership is a user or group membership of the actor that grants a
// permission on a collection or document.
type Membership struct {
	ID         string
	Permission string
}

// Collection is a collection with the actor's memberships on it, what
// Outline's withMembership scope loads for the policies.
type Collection struct {
	*core.Record
	Memberships []Membership
}

func (c *Collection) IsActive() bool {
	return c.GetDateTime("archivedAt").IsZero() && c.GetDateTime("deletedAt").IsZero()
}
func (c *Collection) IsPersonal() bool { return c.GetString("ownerId") != "" }
func (c *Collection) IsPrivate() bool  { return c.GetString("permission") == "" }

// Document is a document with the actor's memberships on it and its
// collection, what Outline's withMembership scope loads for the policies.
// Collection is nil for a draft without a collection, or when the
// collection is deleted.
type Document struct {
	*core.Record
	Memberships []Membership
	Collection  *Collection
}

func (d *Document) IsActive() bool {
	return d.GetDateTime("archivedAt").IsZero() && d.GetDateTime("deletedAt").IsZero()
}
func (d *Document) IsDraft() bool   { return d.GetDateTime("publishedAt").IsZero() }
func (d *Document) IsDeleted() bool { return !d.GetDateTime("deletedAt").IsZero() }

// LoadCollections loads the actor's memberships for each collection.
func LoadCollections(app core.App, actor *Actor, recs []*core.Record) ([]*Collection, error) {
	ids := make([]string, len(recs))
	for i, r := range recs {
		ids[i] = r.Id
	}
	memberships, err := memberships(app, actor.ID(), "outlineCollectionId", ids)
	if err != nil {
		return nil, err
	}
	out := make([]*Collection, len(recs))
	for i, r := range recs {
		out[i] = &Collection{Record: r, Memberships: memberships[r.Id]}
	}
	return out, nil
}

// LoadCollection loads the actor's memberships for one collection.
func LoadCollection(app core.App, actor *Actor, rec *core.Record) (*Collection, error) {
	out, err := LoadCollections(app, actor, []*core.Record{rec})
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// LoadDocuments loads the actor's memberships for each document, and each
// document's collection with the actor's memberships on it. Deleted
// collections are left out unless withDeleted is set, like the paranoid
// option of Outline's withMembership scope.
func LoadDocuments(app core.App, actor *Actor, recs []*core.Record, withDeleted bool) ([]*Document, error) {
	if len(recs) == 0 {
		return nil, nil
	}
	ids := make([]string, len(recs))
	for i, r := range recs {
		ids[i] = r.Id
	}
	memberships, err := memberships(app, actor.ID(), "documentId", ids)
	if err != nil {
		return nil, err
	}
	out, err := LoadTemplates(app, actor, recs, withDeleted)
	for _, d := range out {
		d.Memberships = memberships[d.Id]
	}
	return out, err
}

// LoadTemplates loads the collections of templates, which share the
// documents table, with the actor's memberships on them. Templates have no
// memberships of their own. Deleted collections are left out unless
// withDeleted is set.
func LoadTemplates(app core.App, actor *Actor, recs []*core.Record, withDeleted bool) ([]*Document, error) {
	collectionIDs := make([]string, len(recs))
	for i, r := range recs {
		collectionIDs[i] = r.GetString("outlineCollectionId")
	}
	collections := map[string]*Collection{}
	if collectionIDs = list.NonzeroUniques(collectionIDs); len(collectionIDs) > 0 {
		crecs, err := app.FindRecordsByIds("collections", collectionIDs, func(q *dbx.SelectQuery) error {
			if !withDeleted {
				q.AndWhere(dbx.HashExp{"deletedAt": ""})
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		loaded, err := LoadCollections(app, actor, crecs)
		if err != nil {
			return nil, err
		}
		for _, c := range loaded {
			collections[c.Id] = c
		}
	}

	out := make([]*Document, len(recs))
	for i, r := range recs {
		out[i] = &Document{Record: r, Collection: collections[r.GetString("outlineCollectionId")]}
	}
	return out, nil
}

// LoadDocument is LoadDocuments for one document, leaving out a deleted
// collection.
func LoadDocument(app core.App, actor *Actor, rec *core.Record) (*Document, error) {
	out, err := LoadDocuments(app, actor, []*core.Record{rec}, false)
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// memberships returns the user's direct and group memberships on the
// records with the given ids, keyed by record id. key is the membership
// column that points at the record (outlineCollectionId or documentId).
func memberships(app core.App, userID, key string, ids []string) (map[string][]Membership, error) {
	out := map[string][]Membership{}
	if len(ids) == 0 {
		return out, nil
	}
	in := list.ToInterfaceSlice(ids)
	type row struct {
		ID         string `db:"id"`
		Target     string `db:"target"`
		Permission string `db:"permission"`
	}
	var rows, groupRows []row
	err := app.DB().Select("m.id", "m."+key+" AS target", "m.permission").
		From("user_permissions m").
		Where(dbx.HashExp{"m.userId": userID}).
		AndWhere(dbx.In("m."+key, in...)).
		OrderBy("m.createdAt", "m.id").
		All(&rows)
	if err != nil {
		return nil, err
	}
	err = app.DB().Select("m.id", "m."+key+" AS target", "m.permission").
		From("group_permissions m").
		InnerJoin("groups g", dbx.NewExp("g.id = m.groupId AND g.deletedAt = ''")).
		InnerJoin("group_users gu", dbx.NewExp("gu.groupId = g.id")).
		Where(dbx.HashExp{"gu.userId": userID, "m.deletedAt": ""}).
		AndWhere(dbx.In("m."+key, in...)).
		OrderBy("m.createdAt", "m.id").
		All(&groupRows)
	if err != nil {
		return nil, err
	}
	for _, r := range append(rows, groupRows...) {
		out[r.Target] = append(out[r.Target], Membership{ID: r.ID, Permission: r.Permission})
	}
	return out, nil
}

// includesMembership returns the ids of the memberships with one of the
// permissions, or false.
func includesMembership(ms []Membership, permissions ...string) any {
	var ids []any
	for _, m := range ms {
		for _, p := range permissions {
			if m.Permission == p {
				ids = append(ids, m.ID)
				break
			}
		}
	}
	if len(ids) == 0 {
		return false
	}
	return ids
}
