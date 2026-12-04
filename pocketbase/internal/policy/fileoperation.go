package policy

import (
	"slices"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"
)

// This file ports server/policies/fileOperation.ts and the team's
// createExport ability.

// FileOperationActions are the abilities on a file operation, in the order
// Outline registers them.
var FileOperationActions = []string{"read", "delete"}

// FileOperation is a file operation with its source, what Outline's
// withSource scope loads: the collection or document it exports, deleted
// ones included, with the actor's memberships on them. Collection and
// Document are nil when the operation has none, or it no longer exists.
type FileOperation struct {
	*core.Record
	Collection *Collection
	Document   *Document
}

// LoadFileOperations loads the source of each file operation. The
// documents come first, so that their collections and the operations' own
// collections are fetched together.
func LoadFileOperations(app core.App, actor *Actor, recs []*core.Record) ([]*FileOperation, error) {
	documentIDs := make([]string, len(recs))
	collectionIDs := make([]string, 0, len(recs))
	for i, r := range recs {
		documentIDs[i] = r.GetString("documentId")
		collectionIDs = append(collectionIDs, r.GetString("outlineCollectionId"))
	}

	var drecs []*core.Record
	documentMemberships := map[string][]Membership{}
	if ids := list.NonzeroUniques(documentIDs); len(ids) > 0 {
		var err error
		if drecs, err = findWithout(app, "documents", ids, "text", "content", "state"); err != nil {
			return nil, err
		}
		if documentMemberships, err = memberships(app, actor.ID(), "documentId", ids); err != nil {
			return nil, err
		}
		for _, d := range drecs {
			collectionIDs = append(collectionIDs, d.GetString("outlineCollectionId"))
		}
	}

	collections := map[string]*Collection{}
	if ids := list.NonzeroUniques(collectionIDs); len(ids) > 0 {
		crecs, err := findWithout(app, "collections", ids, "documentStructure", "content", "description")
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

	documents := make(map[string]*Document, len(drecs))
	for _, d := range drecs {
		documents[d.Id] = &Document{Record: d, Memberships: documentMemberships[d.Id], Collection: collections[d.GetString("outlineCollectionId")]}
	}
	out := make([]*FileOperation, len(recs))
	for i, r := range recs {
		out[i] = &FileOperation{
			Record:     r,
			Collection: collections[r.GetString("outlineCollectionId")],
			Document:   documents[r.GetString("documentId")],
		}
	}
	return out, nil
}

// FileOperationPolicies serializes the policies of several file operations.
func FileOperationPolicies(a *Actor, ops []*FileOperation) []Policy {
	out := make([]Policy, len(ops))
	for i, op := range ops {
		p := Policy{ID: op.Id, Abilities: make(map[string]Ability, len(FileOperationActions))}
		for _, action := range FileOperationActions {
			p.Abilities[action] = CanFileOperation(a, action, op)
		}
		out[i] = p
	}
	return out
}

// CanCreateExport is "createExport" (and "createFileOperation") on the
// actor's team. It does not check isTeamMutable, so that a read-only
// workspace can still be exported.
func CanCreateExport(a *Actor) bool { return a.isWorkspaceAdmin() }

// CanFileOperation reports whether the actor may take the action on op.
func CanFileOperation(a *Actor, action string, op *FileOperation) bool {
	switch action {
	case "read":
		return a.inTeam(op.Record) && (a.IsAdmin() && a.isOwnerIfPersonalSource(op) ||
			op.GetString("userId") == a.ID() && a.canAccessSource(op))
	case "delete":
		return a.isTeamAdmin(op.Record) &&
			(op.GetString("type") != "export" || slices.Contains(terminalStates, op.GetString("state")))
	}
	return false
}

// terminalStates are the states an export no longer changes from.
var terminalStates = []string{"complete", "error", "expired"}

// canAccessSource re-checks access to what an export copied, as an export
// is a snapshot that outlives the permissions it was created under.
func (a *Actor) canAccessSource(op *FileOperation) bool {
	switch {
	case op.GetString("type") != "export":
		return true
	case op.GetString("documentId") != "":
		return CanDocument(a, "download", op.Document)
	case op.GetString("outlineCollectionId") != "":
		return CanCollection(a, "download", op.Collection)
	}

	// An export without a collection or document covers the workspace.
	return CanCreateExport(a)
}

// isOwnerIfPersonalSource keeps admins away from the exports of other
// users' personal collections, and of the documents in them.
func (a *Actor) isOwnerIfPersonalSource(op *FileOperation) bool {
	// The owner at the time of the export applies, also after the source
	// moved.
	options := map[string]any{}
	_ = op.UnmarshalJSONField("options", &options)
	if owner, _ := options["personalOwnerId"].(string); owner != "" && owner != a.ID() {
		return false
	}
	c := op.Collection
	if c == nil && op.Document != nil {
		c = op.Document.Collection
	}
	return c == nil || a.isOwnerIfPersonal(c)
}

// findWithout finds the records with the ids, deleted ones included,
// without the columns left out, which hold content that authorizing or
// presenting an export does not need.
func findWithout(app core.App, collection string, ids []string, leftOut ...string) ([]*core.Record, error) {
	c, err := app.FindCachedCollectionByNameOrId(collection)
	if err != nil {
		return nil, err
	}
	var columns []string
	for _, name := range c.Fields.FieldNames() {
		if !slices.Contains(leftOut, name) {
			columns = append(columns, c.Name+"."+name)
		}
	}
	var recs []*core.Record
	err = app.RecordQuery(c).
		Select(columns...).
		AndWhere(dbx.In(c.Name+".id", list.ToInterfaceSlice(ids)...)).
		All(&recs)
	return recs, err
}
