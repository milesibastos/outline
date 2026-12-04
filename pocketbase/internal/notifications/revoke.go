package notifications

import (
	"cmp"
	"context"
	"slices"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// This file ports NotificationsRevokeProcessor and
// RevokeUserNotificationsTask: a notification embeds the title and text of
// its document, so it goes once its recipient can no longer read it.

const (
	notificationsRevokeProcessor = "NotificationsRevokeProcessor"
	revokeTask                   = "RevokeUserNotificationsTask"
)

var revokeEvents = []string{
	"collections.remove_user", "collections.remove_group", "collections.permission_changed",
	"documents.remove_user", "documents.remove_group", "documents.move",
	"documents.restore", "documents.unarchive",
	"groups.remove_user", "groups.delete", "users.demote",
}

// readBatch is how many documents or collections one policy query loads,
// well under SQLite's limit of 32766 bound variables.
const readBatch = 1000

// deleteBatch is how many notifications one transaction deletes, so a
// check of every notification of a user does not hold the write
// connection for long.
const deleteBatch = 100

// revokeScope is RevokeUserNotificationsTask's payload: the user whose
// notifications are checked, limited to a document and the documents
// nested beneath it, or to a collection and its documents, or neither.
type revokeScope struct {
	UserID       string `json:"userId"`
	DocumentID   string `json:"documentId,omitempty"`
	CollectionID string `json:"collectionId,omitempty"`
}

// scheduleRevoke queues RevokeUserNotificationsTask for each user in
// scope, once per user and scope like its jobId, in one transaction.
func (t *tasks) scheduleRevoke(app core.App, scope revokeScope, userIDs ...string) error {
	if len(userIDs) == 0 {
		return nil
	}
	return app.RunInTransaction(func(tx core.App) error {
		for _, id := range userIDs {
			scope.UserID = id
			key := id + ":" + cmp.Or(scope.DocumentID, scope.CollectionID, "all")
			if err := t.jobs.EnqueueWith(tx, revokeTask, scope, jobs.Options{Key: key}); err != nil {
				return err
			}
		}
		return nil
	})
}

// inCollection matches the notifications about the collection or one of
// its documents, deleted ones included.
func inCollection(id string) dbx.Expression {
	return dbx.Or(
		dbx.HashExp{"outlineCollectionId": id},
		dbx.NewExp("documentId IN (SELECT id FROM documents WHERE outlineCollectionId = {:collection})",
			dbx.Params{"collection": id}),
	)
}

// revoke is NotificationsRevokeProcessor: it schedules a check of the
// notifications of each user who may have lost access.
func (t *tasks) revoke(_ context.Context, app core.App, ev events.Event) error {
	switch ev.Name {
	case "collections.remove_user":
		return t.scheduleRevoke(app, revokeScope{CollectionID: ev.CollectionID}, ev.UserID)
	case "documents.remove_user":
		return t.scheduleRevoke(app, revokeScope{DocumentID: ev.DocumentID}, ev.UserID)
	case "collections.remove_group":
		return t.revokeGroup(app, ev.ModelID, revokeScope{CollectionID: ev.CollectionID})
	case "documents.remove_group":
		return t.revokeGroup(app, ev.ModelID, revokeScope{DocumentID: ev.DocumentID})

	// Access lost through a group or a role cannot be scoped to one
	// collection or document, so all of the user's notifications are checked.
	case "groups.remove_user", "users.demote":
		return t.scheduleRevoke(app, revokeScope{}, ev.UserID)
	case "groups.delete":
		return t.revokeGroup(app, ev.ModelID, revokeScope{})

	case "collections.permission_changed":
		return t.revokeRecipients(app, inCollection(ev.CollectionID), revokeScope{CollectionID: ev.CollectionID})

	// A move or a restore can put the document under another collection or
	// parent, which a recipient may not be able to read.
	case "documents.move":
		ids, _ := ev.Data["documentIds"].([]any)
		return t.revokeRecipients(app, dbx.In("documentId", ids...), revokeScope{DocumentID: ev.DocumentID})
	case "documents.restore", "documents.unarchive":
		d, err := findLive(app, "documents", ev.DocumentID)
		if err != nil || d == nil {
			return err
		}
		return t.revokeRecipients(app, inDocumentTree(d.Id, true), revokeScope{DocumentID: d.Id})
	}
	return nil
}

// revokeGroup schedules a check in scope for each member of the group.
func (t *tasks) revokeGroup(app core.App, groupID string, scope revokeScope) error {
	userIDs, err := collections.GroupUserIDs(app, groupID)
	if err != nil {
		return err
	}
	return t.scheduleRevoke(app, scope, userIDs...)
}

// revokeRecipients schedules a check in scope for each user with a
// notification matching where.
func (t *tasks) revokeRecipients(app core.App, where dbx.Expression, scope revokeScope) error {
	var userIDs []string
	err := app.DB().Select("userId").Distinct(true).From(notificationsName).Where(where).Column(&userIDs)
	if err != nil {
		return err
	}
	return t.scheduleRevoke(app, scope, userIDs...)
}

// inDocumentTree matches the notifications about the document or one of
// the documents nested beneath it, only the ones not deleted when live is
// set. The tree is a subquery, so its size is not bound to SQLite's limit
// of variables.
func inDocumentTree(id string, live bool) dbx.Expression {
	filter := ""
	if live {
		filter = " AND d.deletedAt = ''"
	}
	return dbx.NewExp(`documentId IN (
		WITH RECURSIVE tree(id) AS (
			SELECT {:tree}
			UNION
			SELECT d.id FROM documents d JOIN tree ON d.parentDocumentId = tree.id`+filter+`
		)
		SELECT id FROM tree)`, dbx.Params{"tree": id})
}

// revokeUserNotifications is RevokeUserNotificationsTask: it deletes the
// user's notifications in scope about a document or collection they can no
// longer read, and tells their clients.
func (t *tasks) revokeUserNotifications(ctx context.Context, app core.App, s revokeScope) error {
	user, err := findUser(app, s.UserID)
	if err != nil || user == nil {
		return err
	}

	// Only what the checks and the delete events read.
	q := app.RecordQuery(notificationsName).
		Select("id", "userId", "teamId", "documentId", "outlineCollectionId").
		AndWhere(dbx.HashExp{"teamId": user.GetString("teamId"), "userId": user.Id})
	switch {
	case s.DocumentID != "":
		q.AndWhere(inDocumentTree(s.DocumentID, false))
	case s.CollectionID != "":
		q.AndWhere(inCollection(s.CollectionID))
	}
	var ns []*core.Record
	if err := q.All(&ns); err != nil {
		return err
	}
	revoke, err := unreadable(app, user, ns)
	if err != nil || len(revoke) == 0 {
		return err
	}

	// Clients drop the notification on notifications.delete, which is not
	// stored, like Event.schedule.
	ctx = reqctx.WithEvent(reqctx.WithActor(ctx, reqctx.Actor{TeamID: user.GetString("teamId")}),
		reqctx.EventOptions{SkipPersist: true})

	// In batches, so other writes are not held up behind a long check. A
	// retry after a failed batch reads the notifications left.
	for batch := range slices.Chunk(revoke, deleteBatch) {
		err := app.RunInTransaction(func(tx core.App) error {
			for _, n := range batch {
				if err := tx.WithContext(reqctx.WithoutEvent(ctx)).Delete(n); err != nil {
					return err
				}
				if err := events.Record(ctx, tx, t.pub, n, "delete", nil); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// unreadable returns the notifications about a live document, or else a
// live collection, that the user cannot read.
func unreadable(app core.App, user *core.Record, ns []*core.Record) ([]*core.Record, error) {
	var docIDs, collectionIDs []string
	for _, n := range ns {
		if id := n.GetString("documentId"); id != "" {
			docIDs = append(docIDs, id)
		} else if id := n.GetString("outlineCollectionId"); id != "" {
			// Notifications about a collection itself carry no document.
			collectionIDs = append(collectionIDs, id)
		}
	}
	actor, err := policy.ActorFor(app, user)
	if err != nil {
		return nil, err
	}
	canRead := map[string]bool{}

	// In batches, as a check of every notification of a user can name more
	// documents than SQLite binds in one query.
	for batch := range slices.Chunk(list.ToUniqueStringSlice(docIDs), readBatch) {
		var docs []*core.Record
		err := app.RecordQuery("documents").Select(policyColumns(app)...).
			AndWhere(dbx.HashExp{"id": list.ToInterfaceSlice(batch), "deletedAt": ""}).All(&docs)
		if err != nil {
			return nil, err
		}
		loaded, err := policy.LoadDocuments(app, actor, docs, false)
		if err != nil {
			return nil, err
		}
		for _, d := range loaded {
			canRead[d.Id] = policy.CanDocument(actor, "read", d)
		}
	}
	for batch := range slices.Chunk(list.ToUniqueStringSlice(collectionIDs), readBatch) {
		recs, err := app.FindAllRecords("collections",
			dbx.HashExp{"id": list.ToInterfaceSlice(batch), "deletedAt": ""})
		if err != nil {
			return nil, err
		}
		loaded, err := policy.LoadCollections(app, actor, recs)
		if err != nil {
			return nil, err
		}
		for _, c := range loaded {
			canRead[c.Id] = policy.CanCollection(actor, "read", c)
		}
	}
	return slices.DeleteFunc(ns, func(n *core.Record) bool {
		ok, found := canRead[cmp.Or(n.GetString("documentId"), n.GetString("outlineCollectionId"))]
		return !found || ok
	}), nil
}

// policyColumns are the documents columns but the content, which the read
// policy does not need.
func policyColumns(app core.App) []string {
	c, err := app.FindCachedCollectionByNameOrId("documents")
	if err != nil {
		return []string{"*"}
	}
	var out []string
	for _, f := range c.Fields {
		switch f.GetName() {
		case "text", "content", "state", "previousTitles", "summary", "sourceMetadata":
		default:
			out = append(out, "documents."+f.GetName())
		}
	}
	return out
}
