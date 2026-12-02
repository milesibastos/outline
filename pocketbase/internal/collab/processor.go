package collab

import (
	"context"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
)

// AuthorizationEvents are the events CollaborationAuthorizationProcessor
// handles: those after which a user may no longer open a document they are
// editing.
var AuthorizationEvents = []string{
	"collections.add_user",
	"collections.remove_user",
	"collections.add_group",
	"collections.remove_group",
	"collections.permission_changed",
	"collections.archive",
	"collections.delete",
	"documents.add_user",
	"documents.remove_user",
	"documents.add_group",
	"documents.remove_group",
	"documents.move",
	"documents.unpublish",
	"documents.archive",
	"documents.unarchive",
	"documents.delete",
	"documents.permanent_delete",
	"groups.add_user",
	"groups.remove_user",
	"groups.delete",
	"users.demote",
	"users.suspend",
	"users.delete",
	"users.signout",
}

// RegisterProcessor closes collaboration connections whose access may have
// changed, from the events outbox, as CollaborationAuthorizationProcessor:
// connections are authorized once, when they open.
func RegisterProcessor(q *jobs.Queue, collaboration content.Collaboration) {
	q.Processor("CollaborationAuthorizationProcessor", AuthorizationEvents,
		func(ctx context.Context, app core.App, ev events.Event) error {
			target, ok, err := DisconnectTargetFor(app, ev)
			if err != nil || !ok {
				return err
			}
			return collaboration.Disconnect(ctx, target)
		})
}

// DisconnectTargetFor returns the connections an event closes, and false
// when it closes none. The sidecar does not know group memberships, so a
// group's members are listed as users; a group with no members closes
// nothing, as an empty user list would widen the target.
func DisconnectTargetFor(app core.App, ev events.Event) (content.DisconnectTarget, bool, error) {
	var t content.DisconnectTarget
	switch ev.Name {
	// A membership was created, removed or had its permission changed.
	case "collections.add_user", "collections.remove_user":
		if !affectsAccess(ev) {
			return t, false, nil
		}
		t = content.DisconnectTarget{UserIDs: []string{ev.UserID}, CollectionID: ev.CollectionID}

	// A document membership is inherited by the document's published
	// descendants, which have no events of their own, so the document is
	// left out of the target.
	case "documents.add_user", "documents.remove_user":
		if !affectsAccess(ev) {
			return t, false, nil
		}
		t = content.DisconnectTarget{UserIDs: []string{ev.UserID}}

	case "collections.add_group", "collections.remove_group":
		members, err := groupMembers(app, ev.ModelID)
		if err != nil || len(members) == 0 {
			return t, false, err
		}
		t = content.DisconnectTarget{UserIDs: members, CollectionID: ev.CollectionID}

	case "documents.add_group", "documents.remove_group", "groups.delete":
		members, err := groupMembers(app, ev.ModelID)
		if err != nil || len(members) == 0 {
			return t, false, err
		}
		t = content.DisconnectTarget{UserIDs: members}

	case "groups.add_user", "groups.remove_user",
		"users.demote", "users.suspend", "users.delete", "users.signout":
		t = content.DisconnectTarget{UserIDs: []string{ev.UserID}}

	// The collection a document inherits access from changed, for the moved
	// documents and their children.
	case "documents.move":
		ids, _ := ev.Data["documentIds"].([]any)
		for _, id := range ids {
			if s, ok := id.(string); ok {
				t.DocumentIDs = append(t.DocumentIDs, s)
			}
		}
		if len(t.DocumentIDs) == 0 {
			return t, false, nil
		}

	// The rows of permanently deleted documents are gone; descendants were
	// deleted first and closed then.
	case "documents.unpublish", "documents.permanent_delete":
		t = content.DisconnectTarget{DocumentIDs: []string{ev.DocumentID}}

	// The document changed state with its descendants, which have no events
	// of their own.
	case "documents.archive", "documents.unarchive", "documents.delete":
		ids, err := documentTree(app, ev.DocumentID)
		if err != nil {
			return t, false, err
		}
		t = content.DisconnectTarget{DocumentIDs: ids}

	case "collections.permission_changed", "collections.archive", "collections.delete":
		t = content.DisconnectTarget{CollectionID: ev.CollectionID}

	default:
		return t, false, nil
	}
	return t, true, nil
}

// affectsAccess is false for a membership update that did not change the
// permission, such as the index that orders it in the sidebar. Removals
// carry no data.
func affectsAccess(ev events.Event) bool {
	if isNew, ok := ev.Data["isNew"].(bool); ok && !isNew {
		if ev.Changes == nil {
			return false
		}
		_, changed := ev.Changes.Attributes["permission"]
		return changed
	}
	return true
}

func groupMembers(app core.App, groupID string) ([]string, error) {
	var ids []string
	err := app.DB().Select("userId").From("group_users").Where(dbx.HashExp{"groupId": groupID}).Column(&ids)
	return ids, err
}

// documentTree returns the document and all its descendants, archived and
// deleted ones included, as connections may be open to any of them.
func documentTree(app core.App, id string) ([]string, error) {
	var ids []string
	err := app.DB().NewQuery(`
		WITH RECURSIVE tree(id) AS (
			SELECT {:id}
			UNION
			SELECT d.id FROM documents d JOIN tree ON d.parentDocumentId = tree.id
		)
		SELECT id FROM tree`).Bind(dbx.Params{"id": id}).Column(&ids)
	return ids, err
}
