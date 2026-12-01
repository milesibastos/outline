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
	p := Policy{ID: c.Id, Abilities: make(map[string]Ability, len(CollectionActions))}
	for _, action := range CollectionActions {
		p.Abilities[action] = CollectionAbility(a, action, c)
	}
	return p
}

// DocumentPolicy serializes every ability of the actor on d.
func DocumentPolicy(a *Actor, d *Document) Policy {
	p := Policy{ID: d.Id, Abilities: make(map[string]Ability, len(DocumentActions))}
	for _, action := range DocumentActions {
		p.Abilities[action] = DocumentAbility(a, action, d)
	}
	return p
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

func (a *Actor) isOwnerIfPersonal(c *Collection) bool {
	return !c.IsPersonal() || a.isPersonalCollectionOwner(c)
}

var allPermissions = []string{PermissionRead, PermissionReadWrite, PermissionAdmin}

// CollectionAbility is cancan's can() for an action on a collection.
func CollectionAbility(a *Actor, action string, c *Collection) Ability {
	if c == nil {
		return false
	}
	return flatten(collectionCondition(a, action, c))
}

func collectionCondition(a *Actor, action string, c *Collection) any {
	can := func(action string) Ability { return CollectionAbility(a, action, c) }
	ms := c.Memberships
	switch action {
	case "move":
		return and(c.IsActive(), !c.IsPersonal(), a.isTeamAdmin(c.Record))

	case "read":
		if !a.inTeam(c.Record) {
			return false
		}
		if c.IsPersonal() {
			return a.isPersonalCollectionOwner(c)
		}
		if a.IsAdmin() {
			return true
		}
		if c.IsPrivate() || a.IsGuest() {
			return includesMembership(ms, allPermissions...)
		}
		return true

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
			return includesMembership(ms, allPermissions...)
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
		return and(a.inTeam(c.Record), c.IsActive(), a.isOwnerIfPersonal(c), or(
			a.isPersonalCollectionOwner(c),
			a.isTeamAdmin(c.Record),
			includesMembership(ms, PermissionAdmin),
		))

	case "archive", "pin", "manageUsers":
		// A personal collection cannot be archived, has no page to pin to,
		// and only its owner is a member of it.
		return and(!c.IsPersonal(), can("update"))

	case "manageOwners":
		return and(c.IsActive(), a.Entitled(FeatureDocumentOwners), can("manageUsers"))

	case "export":
		return and(c.IsActive(), can("download"), a.isOwnerIfPersonal(c), or(
			a.isPersonalCollectionOwner(c),
			a.isTeamAdmin(c.Record),
			includesMembership(ms, PermissionAdmin),
		))

	case "delete":
		return and(a.inTeam(c.Record), c.GetDateTime("deletedAt").IsZero(), !c.IsPersonal(), or(
			a.isTeamAdmin(c.Record),
			includesMembership(ms, PermissionAdmin),
		))

	case "restore":
		return and(a.inTeam(c.Record), !c.IsActive(), a.isOwnerIfPersonal(c), or(
			a.isPersonalCollectionOwner(c),
			a.isTeamAdmin(c.Record),
			includesMembership(ms, PermissionAdmin),
		))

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
	return slices.Contains(jsonStrings(d.Record, "ownerIds"), a.ID()) && a.Entitled(FeatureDocumentOwners)
}

// isPersonalOwner: the owner of a personal collection can always move,
// archive and delete its documents, also when it is read-only.
func (a *Actor) isPersonalOwner(d *Document) bool { return a.isPersonalCollectionOwner(d.Collection) }

func (a *Actor) isDraftCreator(d *Document) bool {
	return d.IsDraft() && a.ID() == d.GetString("createdById")
}

// commentingDisabled reports whether the collection turned comments off.
// Outline's commenting is null unless set, and only false disables comments.
func commentingDisabled(c *Collection) bool {
	var v any
	if err := c.UnmarshalJSONField("commenting", &v); err != nil {
		return false
	}
	return v == false
}

// DocumentAbility is cancan's can() for an action on a document.
func DocumentAbility(a *Actor, action string, d *Document) Ability {
	if d == nil {
		return false
	}
	return flatten(documentCondition(a, action, d))
}

func documentCondition(a *Actor, action string, d *Document) any {
	can := func(action string) Ability { return DocumentAbility(a, action, d) }
	canCollection := func(action string) Ability { return CollectionAbility(a, action, d.Collection) }
	ms := d.Memberships
	c := d.Collection
	collectionPersonal := c != nil && c.IsPersonal()

	switch action {
	case "read":
		return and(a.inTeam(d.Record), or(
			includesMembership(ms, allPermissions...),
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
			or(c == nil, !commentingDisabled(c)))

	case "star", "unstar", "subscribe", "unsubscribe":
		return and(can("read"))

	case "share":
		return and(d.IsActive(), can("read"), or(c == nil, canCollection("shareDocument")))

	case "update":
		return and(d.IsActive(), can("read"), a.isCollectionWritable(c), or(
			includesMembership(ms, PermissionReadWrite, PermissionAdmin),
			or(canCollection("updateDocument"), and(a.isDraftCreator(d))),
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
				and(a.isDraftCreator(d)),
				and(d.IsDraft() && c == nil),
			)),
			and(d.IsActive(), a.isPersonalOwner(d)),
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
			a.isPersonalOwner(d),
			and(c == nil, a.ID() == d.GetString("createdById")),
		))

	case "restore":
		return and(!a.IsGuest(), !a.IsViewer(), d.IsDeleted(), a.inTeam(d.Record), or(
			includesMembership(ms, PermissionReadWrite, PermissionAdmin),
			and(!d.IsDraft(), canCollection("updateDocument")),
			and(a.isDraftCreator(d)),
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
			a.isPersonalOwner(d),
		))

	case "unarchive":
		return and(!a.IsGuest(), !a.IsViewer(), !d.IsDraft(), !d.IsDeleted(),
			!d.GetDateTime("archivedAt").IsZero(), can("read"), or(
				includesMembership(ms, PermissionReadWrite, PermissionAdmin),
				canCollection("updateDocument"),
				and(a.isDraftCreator(d)),
			))

	case "updateDeprecatedReason":
		return and(or(can("unarchive"), can("restore")))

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

// jsonStrings reads a JSON array of strings from a record field.
func jsonStrings(rec *core.Record, field string) []string {
	var out []string
	_ = rec.UnmarshalJSONField(field, &out)
	return out
}

// actorFor loads the workspace of a user.
func actorFor(app core.App, user *core.Record) (*Actor, error) {
	team, err := app.FindRecordById("teams", user.GetString("teamId"))
	if err != nil {
		return nil, err
	}
	return NewActor(user, team), nil
}

func canDocument(app core.App, user, doc *core.Record, action string) (bool, error) {
	actor, err := actorFor(app, user)
	if err != nil {
		return false, err
	}
	d, err := LoadDocument(app, actor, doc)
	if err != nil {
		return false, err
	}
	return CanDocument(actor, action, d), nil
}

// CanReadDocument reports whether the workspace user may read the document,
// for callers that hold plain records (the collaboration server, files).
func CanReadDocument(app core.App, user, doc *core.Record) (bool, error) {
	return canDocument(app, user, doc, "read")
}

// CanUpdateDocument reports whether the workspace user may change the
// document.
func CanUpdateDocument(app core.App, user, doc *core.Record) (bool, error) {
	return canDocument(app, user, doc, "update")
}
