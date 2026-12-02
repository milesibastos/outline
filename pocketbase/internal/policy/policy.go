// Package policy ports Outline's permission policies for collections and
// documents (server/policies/collection.ts, document.ts and utils.ts), and
// serializes them for API responses as server/presenters/policy.ts does.
//
// Load a record with LoadCollection or LoadDocument, which fetch the actor's
// memberships like Outline's withMembership scope, then ask
// CollectionAbility / DocumentAbility for one action or Collection /
// Document for the whole policy.
package policy

import (
	"slices"

	"github.com/pocketbase/pocketbase/core"
)

// CollectionActions are the abilities on a collection, in the order Outline
// registers them.
var CollectionActions = []string{
	"move", "read", "duplicate", "download", "star", "unstar", "readDocument",
	"subscribe", "unsubscribe", "share", "shareDocument", "updateDocument",
	"createDocument", "deleteDocument", "createTemplate", "manageTemplate",
	"update", "archive", "pin", "manageUsers", "manageOwners", "export",
	"delete", "restore", "updateDeprecatedReason",
}

// DocumentActions are the abilities on a document, in the order Outline
// registers them.
var DocumentActions = []string{
	"read", "listRevisions", "listViews", "download", "comment", "star",
	"unstar", "subscribe", "unsubscribe", "share", "update", "publish",
	"manageUsers", "manageOwners", "duplicate", "move", "createChildDocument",
	"updateInsights", "pin", "unpin", "pinToHome", "delete", "restore",
	"permanentDelete", "archive", "unarchive", "updateDeprecatedReason",
	"unpublish",
}

// Policy is a serialized policy: the record id and every ability on it.
type Policy struct {
	ID        string             `json:"id"`
	Abilities map[string]Ability `json:"abilities"`
}

// CollectionPolicy serializes every ability of the actor on c.
func CollectionPolicy(a *Actor, c *Collection) Policy {
	return newEvaluator(a).collectionPolicy(c)
}

// CollectionPolicies serializes the policies of several collections.
func CollectionPolicies(a *Actor, cs []*Collection) []Policy {
	ev := newEvaluator(a)
	out := make([]Policy, len(cs))
	for i, c := range cs {
		out[i] = ev.collectionPolicy(c)
	}
	return out
}

// DocumentPolicy serializes every ability of the actor on d.
func DocumentPolicy(a *Actor, d *Document) Policy {
	return newEvaluator(a).documentPolicy(d)
}

// DocumentPolicies serializes the policies of several documents. Documents
// in the same collection share its abilities.
func DocumentPolicies(a *Actor, ds []*Document) []Policy {
	ev := newEvaluator(a)
	out := make([]Policy, len(ds))
	for i, d := range ds {
		out[i] = ev.documentPolicy(d)
	}
	return out
}

func (ev *evaluator) collectionPolicy(c *Collection) Policy {
	p := Policy{ID: c.Id, Abilities: make(map[string]Ability, len(CollectionActions))}
	for _, action := range CollectionActions {
		p.Abilities[action] = ev.collection(action, c)
	}
	return p
}

func (ev *evaluator) documentPolicy(d *Document) Policy {
	p := Policy{ID: d.Id, Abilities: make(map[string]Ability, len(DocumentActions))}
	for _, action := range DocumentActions {
		p.Abilities[action] = ev.document(action, d)
	}
	return p
}

// evaluator remembers the abilities it computed. Conditions refer to each
// other heavily (most document abilities start with "read" and the
// collection's abilities), so a policy computes each one once, like
// cancan's scope. It lives for one call, as records can change after it.
type evaluator struct {
	a    *Actor
	memo map[evalKey]Ability
}

type evalKey struct {
	target any
	action string
}

func newEvaluator(a *Actor) *evaluator {
	return &evaluator{a: a, memo: map[evalKey]Ability{}}
}

func (ev *evaluator) remember(target any, action string, compute func() any) Ability {
	key := evalKey{target, action}
	if v, ok := ev.memo[key]; ok {
		return v
	}
	v := flatten(compute())
	ev.memo[key] = v
	return v
}

func (ev *evaluator) collection(action string, c *Collection) Ability {
	if c == nil {
		return false
	}
	return ev.remember(c, action, func() any { return ev.collectionCondition(action, c) })
}

func (ev *evaluator) document(action string, d *Document) Ability {
	if d == nil {
		return false
	}
	return ev.remember(d, action, func() any { return ev.documentCondition(action, d) })
}

// CanCollection reports whether the actor may take the action on c.
func CanCollection(a *Actor, action string, c *Collection) bool {
	return Allowed(CollectionAbility(a, action, c))
}

// CanDocument reports whether the actor may take the action on d.
func CanDocument(a *Actor, action string, d *Document) bool {
	return Allowed(DocumentAbility(a, action, d))
}

// --- team ------------------------------------------------------------------

func (a *Actor) isTeam(team *core.Record) bool { return team != nil && a.TeamID() == team.Id }

func (a *Actor) inTeam(rec *core.Record) bool {
	return rec != nil && a.TeamID() == rec.GetString("teamId")
}

func (a *Actor) isTeamAdmin(rec *core.Record) bool { return a.inTeam(rec) && a.IsAdmin() }

// CanCreateCollection is "createCollection" on the actor's team.
func CanCreateCollection(a *Actor) bool {
	return Allowed(and(!a.IsGuest(), !a.IsViewer(), a.isTeam(a.Team),
		or(a.IsAdmin(), a.Team != nil && a.Team.GetBool("memberCollectionCreate"))))
}

// CanImportCollection is "importCollection" on the actor's team.
func CanImportCollection(a *Actor) bool { return a.isTeam(a.Team) && a.IsAdmin() }

// CanAudit is "audit" on the actor's team: admins of a plan with the audit
// log. Self-hosted teams are on the Community plan, so it is always false.
func CanAudit(a *Actor) bool { return a.isTeam(a.Team) && a.IsAdmin() && a.Entitled(FeatureAuditLog) }

// CanCreatePersonalCollection is "createPersonalCollection" on the actor's
// team.
func CanCreatePersonalCollection(a *Actor) bool {
	return Allowed(and(!a.IsGuest(), !a.IsViewer(), a.isTeam(a.Team), truthy(a.Preference("personalDocs"))))
}

// CanCreateDocument is "createDocument" on the actor's team.
func CanCreateDocument(a *Actor) bool {
	return !a.IsGuest() && !a.IsViewer() && a.isTeam(a.Team)
}

// --- collections -----------------------------------------------------------

func (a *Actor) isPersonalCollectionOwner(c *Collection) bool {
	return c != nil && c.IsPersonal() && a.inTeam(c.Record) && c.GetString("ownerId") == a.ID()
}

// isCollectionWritable: a personal collection is read-only while the team
// has personal documents turned off.
func (a *Actor) isCollectionWritable(c *Collection) bool {
	return c == nil || !c.IsPersonal() || truthy(a.Preference("personalDocs"))
}

// collectionManager: the owner of a personal collection, a workspace admin
// or a member with the manage permission.
func (a *Actor) collectionManager(c *Collection) any {
	return or(a.isPersonalCollectionOwner(c), a.isTeamAdmin(c.Record), includesMembership(c.Memberships, PermissionAdmin))
}

func (a *Actor) isOwnerIfPersonal(c *Collection) bool {
	return !c.IsPersonal() || a.isPersonalCollectionOwner(c)
}

// Permissions are the membership permissions, weakest first.
var Permissions = []string{PermissionRead, PermissionReadWrite, PermissionAdmin}

// CollectionAbility is cancan's can() for an action on a collection.
func CollectionAbility(a *Actor, action string, c *Collection) Ability {
	return newEvaluator(a).collection(action, c)
}

func (ev *evaluator) collectionCondition(action string, c *Collection) any {
	a := ev.a
	can := func(action string) Ability { return ev.collection(action, c) }
	ms := c.Memberships
	switch action {
	case "move":
		return and(c.IsActive(), !c.IsPersonal(), a.isTeamAdmin(c.Record))

	case "read":
		if a.inTeam(c.Record) && !c.IsPersonal() && a.IsAdmin() {
			return true
		}
		return can("readDocument")

	case "duplicate":
		return and(c.IsActive(), !c.IsPersonal(), can("read"), CanCreateCollection(a))

	case "download":
		return and(can("read"), or(and(!a.IsGuest(), !a.IsViewer()), truthy(a.Preference("viewersCanExport"))))

	case "star", "unstar":
		return and(!c.IsPersonal(), can("readDocument"))

	case "readDocument", "subscribe", "unsubscribe":
		if !a.inTeam(c.Record) {
			return false
		}
		if c.IsPersonal() {
			return a.isPersonalCollectionOwner(c)
		}
		if c.IsPrivate() || a.IsGuest() {
			return includesMembership(ms, Permissions...)
		}
		return true

	case "share":
		return and(!c.IsPersonal(), can("shareDocument"))

	case "shareDocument":
		if a.IsGuest() || !a.inTeam(c.Record) || !c.GetBool("sharing") {
			return false
		}
		if c.IsPersonal() {
			return a.isPersonalCollectionOwner(c)
		}
		if !c.IsPrivate() && a.IsAdmin() {
			return true
		}
		if c.GetString("permission") != PermissionReadWrite || a.IsViewer() {
			return includesMembership(ms, PermissionReadWrite, PermissionAdmin)
		}
		return true

	case "updateDocument", "createDocument", "deleteDocument":
		if !a.inTeam(c.Record) || !a.isCollectionWritable(c) || (action != "updateDocument" && !c.IsActive()) {
			return false
		}
		if c.IsPersonal() {
			return a.isPersonalCollectionOwner(c)
		}
		if c.GetString("permission") != PermissionReadWrite || a.IsViewer() || a.IsGuest() {
			return includesMembership(ms, PermissionReadWrite, PermissionAdmin)
		}
		return true

	case "createTemplate", "manageTemplate":
		return and(c.IsActive(), a.inTeam(c.Record), !c.IsPersonal(), or(
			a.isTeamAdmin(c.Record),
			includesMembership(ms, PermissionAdmin),
			and(
				c.GetString("templateManagement") == PermissionReadWrite,
				!a.IsGuest(),
				or(
					and(c.GetString("permission") == PermissionReadWrite, !a.IsViewer()),
					includesMembership(ms, PermissionReadWrite, PermissionAdmin),
				),
			),
		))

	case "update":
		return and(a.inTeam(c.Record), c.IsActive(), a.isOwnerIfPersonal(c), a.collectionManager(c))

	case "archive", "pin", "manageUsers":
		// A personal collection cannot be archived, has no page to pin to,
		// and only its owner is a member of it.
		return and(!c.IsPersonal(), can("update"))

	case "manageOwners":
		return and(c.IsActive(), a.Entitled(FeatureDocumentOwners), can("manageUsers"))

	case "export":
		return and(c.IsActive(), can("download"), a.isOwnerIfPersonal(c), a.collectionManager(c))

	case "delete":
		return and(a.inTeam(c.Record), c.GetDateTime("deletedAt").IsZero(), !c.IsPersonal(), or(
			a.isTeamAdmin(c.Record),
			includesMembership(ms, PermissionAdmin),
		))

	case "restore":
		return and(a.inTeam(c.Record), !c.IsActive(), a.isOwnerIfPersonal(c), a.collectionManager(c))

	case "updateDeprecatedReason":
		return and(!c.GetDateTime("archivedAt").IsZero(), c.GetDateTime("deletedAt").IsZero(),
			a.inTeam(c.Record), can("restore"))
	}
	return false
}

// --- documents -------------------------------------------------------------

// isDocumentOwner: ownership only counts when the team is entitled to
// document owners.
func (a *Actor) isDocumentOwner(d *Document) bool {
	return slices.Contains(d.GetStringSlice("ownerIds"), a.ID()) && a.Entitled(FeatureDocumentOwners)
}

func (a *Actor) isDraftCreator(d *Document) bool {
	return d.IsDraft() && a.ID() == d.GetString("createdById")
}

// commentingDisabled reports whether the collection turned comments off.
// Outline's commenting is null unless set, and only false disables comments.
func commentingDisabled(c *Collection) bool {
	if c == nil {
		return false
	}
	var v any
	if err := c.UnmarshalJSONField("commenting", &v); err != nil {
		return false
	}
	return v == false
}

// DocumentAbility is cancan's can() for an action on a document.
func DocumentAbility(a *Actor, action string, d *Document) Ability {
	return newEvaluator(a).document(action, d)
}

func (ev *evaluator) documentCondition(action string, d *Document) any {
	a := ev.a
	can := func(action string) Ability { return ev.document(action, d) }
	canCollection := func(action string) Ability { return ev.collection(action, d.Collection) }
	ms := d.Memberships
	c := d.Collection
	collectionPersonal := c != nil && c.IsPersonal()

	switch action {
	case "read":
		return and(a.inTeam(d.Record), or(
			includesMembership(ms, Permissions...),
			and(d.IsDraft(), a.ID() == d.GetString("createdById")),
			// Drafts are not shared through the collection.
			and(!d.IsDraft(), canCollection("readDocument")),
		))

	case "listRevisions", "listViews":
		return or(and(!a.IsGuest(), can("read")), and(a.IsGuest(), can("update")))

	case "download":
		return and(can("read"), or(and(!a.IsGuest(), !a.IsViewer()), truthy(a.Preference("viewersCanExport"))))

	case "comment":
		commenting := a.Preference("commenting")
		enabled := commenting != CommentingNone && commenting != false
		return and(d.IsActive(), can("read"), enabled,
			or(!a.IsGuest(), commenting == CommentingEveryone),
			!commentingDisabled(c))

	case "star", "unstar", "subscribe", "unsubscribe":
		return can("read")

	case "share":
		return and(d.IsActive(), can("read"), or(c == nil, canCollection("shareDocument")))

	case "update":
		return and(d.IsActive(), can("read"), a.isCollectionWritable(c), or(
			includesMembership(ms, PermissionReadWrite, PermissionAdmin),
			canCollection("updateDocument"),
			a.isDraftCreator(d),
		))

	case "publish":
		return and(d.IsDraft(), can("update"))

	case "manageUsers":
		return and(can("read"), or(
			includesMembership(ms, PermissionAdmin),
			and(!collectionPersonal, a.isTeamAdmin(d.Record)),
			canCollection("update"),
			a.isDraftCreator(d),
			and(a.isDocumentOwner(d), can("update")),
		))

	case "manageOwners":
		return and(d.IsActive(), a.Entitled(FeatureDocumentOwners), can("manageUsers"))

	case "duplicate":
		// Read access is enough: the destination is authorized separately.
		return and(d.IsActive(), can("read"), or(CanCreateDocument(a), can("update")))

	case "move":
		return or(
			and(can("update"), or(
				includesMembership(ms, PermissionReadWrite, PermissionAdmin),
				canCollection("updateDocument"),
				a.isDraftCreator(d),
				d.IsDraft() && c == nil,
			)),
			and(d.IsActive(), a.isPersonalCollectionOwner(c)),
		)

	case "createChildDocument":
		return and(!d.IsDraft(), can("update"))

	case "updateInsights", "pin", "unpin":
		// Pins and insights are not shown for documents in a personal collection.
		return and(!d.IsDraft(), !a.IsGuest(), !collectionPersonal, can("update"), canCollection("update"))

	case "pinToHome":
		return and(!d.IsDraft(), d.IsActive(), !collectionPersonal, a.isTeamAdmin(d.Record))

	case "delete":
		return and(!d.IsDeleted(), a.inTeam(d.Record), or(
			can("unarchive"),
			can("update"),
			a.isPersonalCollectionOwner(c),
			and(c == nil, a.ID() == d.GetString("createdById")),
		))

	case "restore":
		return and(!a.IsGuest(), !a.IsViewer(), d.IsDeleted(), a.inTeam(d.Record), or(
			includesMembership(ms, PermissionReadWrite, PermissionAdmin),
			and(!d.IsDraft(), canCollection("updateDocument")),
			a.isDraftCreator(d),
		))

	case "permanentDelete":
		return and(!a.IsGuest(), d.IsDeleted(), a.isTeamAdmin(d.Record),
			or(!collectionPersonal, a.isPersonalCollectionOwner(c)))

	case "archive":
		return and(!d.IsDraft(), d.IsActive(), or(
			and(can("update"), or(
				includesMembership(ms, PermissionAdmin),
				and(!collectionPersonal, a.isTeamAdmin(d.Record), can("read")),
				canCollection("updateDocument"),
				a.isDocumentOwner(d),
			)),
			a.isPersonalCollectionOwner(c),
		))

	case "unarchive":
		return and(!a.IsGuest(), !a.IsViewer(), !d.IsDraft(), !d.IsDeleted(),
			!d.GetDateTime("archivedAt").IsZero(), can("read"), or(
				includesMembership(ms, PermissionReadWrite, PermissionAdmin),
				canCollection("updateDocument"),
				a.isDraftCreator(d),
			))

	case "updateDeprecatedReason":
		return or(can("unarchive"), can("restore"))

	case "unpublish":
		if a.IsGuest() || a.IsViewer() || !d.IsActive() || d.IsDraft() || c == nil {
			return false
		}
		// Documents in a personal collection are already private to the owner.
		if c.IsPersonal() || !Allowed(canCollection("updateDocument")) {
			return false
		}
		return a.inTeam(d.Record)
	}
	return false
}

// ActorFor returns the actor for a workspace user, loading the workspace.
func ActorFor(app core.App, user *core.Record) (*Actor, error) {
	team, err := app.FindRecordById("teams", user.GetString("teamId"))
	if err != nil {
		return nil, err
	}
	return NewActor(user, team), nil
}

// CanDocumentRecord checks an action on a document for an actor that holds
// plain records. A deleted document allows nothing, as Outline finds
// documents through its paranoid scope before checking policies.
func CanDocumentRecord(app core.App, actor *Actor, doc *core.Record, action string) (bool, error) {
	if !doc.GetDateTime("deletedAt").IsZero() {
		return false, nil
	}
	d, err := LoadDocument(app, actor, doc)
	if err != nil {
		return false, err
	}
	return CanDocument(actor, action, d), nil
}

func canDocument(app core.App, user, doc *core.Record, action string) (bool, error) {
	actor, err := ActorFor(app, user)
	if err != nil {
		return false, err
	}
	return CanDocumentRecord(app, actor, doc, action)
}

// CanReadDocument reports whether the workspace user may read the document,
// for callers that hold plain records (the collaboration server).
func CanReadDocument(app core.App, user, doc *core.Record) (bool, error) {
	return canDocument(app, user, doc, "read")
}

// CanUpdateDocument reports whether the workspace user may change the
// document.
func CanUpdateDocument(app core.App, user, doc *core.Record) (bool, error) {
	return canDocument(app, user, doc, "update")
}
