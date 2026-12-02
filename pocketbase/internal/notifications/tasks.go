package notifications

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Processors and tasks, by their Node class names.
const (
	notificationsProcessor        = "NotificationsProcessor"
	documentSubscriptionProcessor = "DocumentSubscriptionProcessor"

	documentPublishedTask  = "DocumentPublishedNotificationsTask"
	documentAddUserTask    = "DocumentAddUserNotificationsTask"
	documentAddOwnerTask   = "DocumentAddOwnerNotificationsTask"
	documentAddGroupTask   = "DocumentAddGroupNotificationsTask"
	collectionCreatedTask  = "CollectionCreatedNotificationsTask"
	collectionAddUserTask  = "CollectionAddUserNotificationsTask"
	collectionAddOwnerTask = "CollectionAddOwnerNotificationsTask"
	groupUserTask          = "GroupUserNotificationsTask"

	collectionSubscriptionAddOwnerTask   = "CollectionSubscriptionAddOwnerTask"
	collectionSubscriptionRemoveUserTask = "CollectionSubscriptionRemoveUserTask"
	documentSubscriptionAddOwnerTask     = "DocumentSubscriptionAddOwnerTask"
	documentSubscriptionRemoveUserTask   = "DocumentSubscriptionRemoveUserTask"
)

// notificationEvents are the events NotificationsProcessor handles. Node's
// processor also handles access_requests.create, revisions.create and the
// comment events; their tasks come with those ports.
var notificationEvents = []string{
	"documents.publish", "documents.add_user", "documents.add_owner", "documents.add_group",
	"collections.create", "collections.add_user", "collections.add_owner",
	"groups.add_user", "groups.remove_user",
}

// subscriptionEvents are the events DocumentSubscriptionProcessor handles.
var subscriptionEvents = []string{
	"collections.remove_user", "collections.remove_group",
	"documents.remove_user", "documents.remove_group",
	"documents.add_owner", "collections.add_owner",
}

// tasks runs the notification processors and tasks. Every task's payload
// is the event, as in Node.
type tasks struct {
	jobs service.Enqueuer
	pub  events.Publisher
}

type perform = func(ctx context.Context, app core.App, ev events.Event) error

// RegisterTasks registers NotificationsProcessor and
// DocumentSubscriptionProcessor, which create notifications and
// subscriptions as documents, collections and groups change, and their
// tasks.
func RegisterTasks(q *jobs.Queue) {
	t := &tasks{jobs: q, pub: q}
	for name, fn := range t.notificationTasks() {
		jobs.Define(q, name, jobs.TaskOptions{Priority: jobs.PriorityBackground}, fn)
	}
	for name, fn := range t.subscriptionTasks() {
		jobs.Define(q, name, jobs.TaskOptions{}, fn)
	}
	q.Processor(notificationsProcessor, notificationEvents, t.notifications)
	q.Processor(documentSubscriptionProcessor, subscriptionEvents, t.subscriptions)
}

// notificationTasks are the tasks NotificationsProcessor schedules. They
// run at background priority.
func (t *tasks) notificationTasks() map[string]perform {
	return map[string]perform{
		documentPublishedTask:  t.documentPublished,
		documentAddUserTask:    t.documentAddUser,
		documentAddOwnerTask:   t.documentAddOwner,
		documentAddGroupTask:   t.documentAddGroup,
		collectionCreatedTask:  t.collectionCreated,
		collectionAddUserTask:  t.collectionAddUser,
		collectionAddOwnerTask: t.collectionAddOwner,
		groupUserTask:          t.groupUser,
	}
}

// subscriptionTasks are the tasks DocumentSubscriptionProcessor schedules.
func (t *tasks) subscriptionTasks() map[string]perform {
	return map[string]perform{
		collectionSubscriptionAddOwnerTask:   t.collectionSubscriptionAddOwner,
		collectionSubscriptionRemoveUserTask: t.collectionSubscriptionRemoveUser,
		documentSubscriptionAddOwnerTask:     t.documentSubscriptionAddOwner,
		documentSubscriptionRemoveUserTask:   t.documentSubscriptionRemoveUser,
	}
}

// --- Processors --------------------------------------------------------------

// notifications is NotificationsProcessor: it schedules the task that
// notifies users of the event.
func (t *tasks) notifications(_ context.Context, app core.App, ev events.Event) error {
	ownEvent := ev.UserID == ev.ActorID
	var task string
	switch ev.Name {
	case "documents.publish":
		// Never notify of a batch import.
		if ev.Data["source"] == "import" {
			return nil
		}
		task = documentPublishedTask
	case "documents.add_user":
		if !isNew(ev) || ownEvent {
			return nil
		}
		task = documentAddUserTask
	case "documents.add_owner":
		if ownEvent {
			return nil
		}
		task = documentAddOwnerTask
	case "documents.add_group":
		if !isNew(ev) {
			return nil
		}
		task = documentAddGroupTask
	case "collections.create":
		if ev.Changes != nil && !isEmpty(ev.Changes.Attributes["apiImportId"]) {
			return nil
		}
		task = collectionCreatedTask
	case "collections.add_user":
		if !isNew(ev) || ownEvent {
			return nil
		}
		task = collectionAddUserTask
	case "collections.add_owner":
		if ownEvent {
			return nil
		}
		task = collectionAddOwnerTask
	case "groups.add_user", "groups.remove_user":
		if ownEvent {
			return nil
		}
		task = groupUserTask
	default:
		return nil
	}
	return t.jobs.Enqueue(app, task, ev)
}

// subscriptions is DocumentSubscriptionProcessor: it subscribes new owners,
// and unsubscribes users who lost access, one by one for a group.
func (t *tasks) subscriptions(_ context.Context, app core.App, ev events.Event) error {
	switch ev.Name {
	case "collections.remove_user":
		return t.jobs.Enqueue(app, collectionSubscriptionRemoveUserTask, ev)
	case "collections.remove_group":
		return t.forGroupUsers(app, ev, "collections.remove_user", collectionSubscriptionRemoveUserTask)
	case "documents.remove_user":
		return t.jobs.Enqueue(app, documentSubscriptionRemoveUserTask, ev)
	case "documents.remove_group":
		return t.forGroupUsers(app, ev, "documents.remove_user", documentSubscriptionRemoveUserTask)
	case "documents.add_owner":
		return t.jobs.Enqueue(app, documentSubscriptionAddOwnerTask, ev)
	case "collections.add_owner":
		return t.jobs.Enqueue(app, collectionSubscriptionAddOwnerTask, ev)
	}
	return nil
}

// forGroupUsers schedules task for each member of the event's group (its
// modelId), as a copy of the event named name about that member.
func (t *tasks) forGroupUsers(app core.App, ev events.Event, name, task string) error {
	ids, err := collections.GroupUserIDs(app, ev.ModelID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := t.jobs.Enqueue(app, task, withUser(ev, name, id)); err != nil {
			return err
		}
	}
	return nil
}

// withUser returns a copy of the event, renamed, about another user.
func withUser(ev events.Event, name, userID string) events.Event {
	ev.Name = name
	ev.UserID = userID
	return ev
}

func isNew(ev events.Event) bool {
	v, _ := ev.Data["isNew"].(bool)
	return v
}

func isEmpty(v any) bool {
	return v == nil || v == "" || v == false
}

// --- Notification tasks ----------------------------------------------------

// documentPublished is DocumentPublishedNotificationsTask: it subscribes the
// collaborators and the users mentioned, notifies mentioned users and the
// members of mentioned groups, and then everyone who asked to hear about
// new documents.
func (t *tasks) documentPublished(ctx context.Context, app core.App, ev events.Event) error {
	d, err := documents.Find(app, ev.DocumentID, false)
	if err != nil || d == nil {
		return err
	}

	// createSubscriptionsForDocument.
	var collaborators []*core.Record
	if ids := d.GetStringSlice("collaboratorIds"); len(ids) > 0 {
		err := app.RecordQuery("users").
			AndWhere(dbx.HashExp{"id": list.ToInterfaceSlice(ids), "deletedAt": ""}).All(&collaborators)
		if err != nil {
			return err
		}
	}
	if err := subscribeAll(ctx, app, collaborators, d, ev); err != nil {
		return err
	}

	content := json.RawMessage(d.GetString("content"))
	notify := func(event, userID, actorID string, extra map[string]any) error {
		fields := map[string]any{
			"event": event, "userId": userID, "actorId": actorID,
			"teamId": d.GetString("teamId"), "documentId": d.Id,
		}
		for k, v := range extra {
			fields[k] = v
		}
		_, err := createNotification(ctx, app, t.pub, fields)
		return err
	}

	// Mentioned users first.
	processed := map[string]bool{}
	mentioned := map[string]bool{}
	var toSubscribe []*core.Record
	for _, m := range parseMentions(content, "user") {
		if processed[m.ModelID] {
			continue
		}
		processed[m.ModelID] = true
		actorID := cmp.Or(m.ActorID, ev.ActorID)
		recipient := findUser(app, m.ModelID)
		if recipient == nil || recipient.Id == actorID {
			continue
		}
		if ok, err := canAccessDocument(app, recipient, d.Id); err != nil {
			return err
		} else if !ok {
			continue
		}
		toSubscribe = append(toSubscribe, recipient)
		if subscribedTo(recipient, "documents.mentioned") {
			if err := notify("documents.mentioned", recipient.Id, actorID, nil); err != nil {
				return err
			}
			mentioned[recipient.Id] = true
		}
	}
	if err := subscribeAll(ctx, app, toSubscribe, d, ev); err != nil {
		return err
	}

	// Then the members of mentioned groups, who are not subscribed.
	groupsDone := map[string]bool{}
	for _, m := range parseMentions(content, "group") {
		if groupsDone[m.ModelID] {
			continue
		}
		groupsDone[m.ModelID] = true
		actorID := cmp.Or(m.ActorID, ev.ActorID)
		if g := findLive(app, "groups", m.ModelID); g != nil && g.GetBool("disableMentions") {
			continue
		}
		var userIDs []string
		err := app.DB().Select("userId").From("group_users").Where(dbx.HashExp{"groupId": m.ModelID}).
			OrderBy("permission ASC").Column(&userIDs)
		if err != nil {
			return err
		}
		for _, id := range userIDs {
			recipient := findUser(app, id)
			if recipient == nil || recipient.Id == actorID || !subscribedTo(recipient, "documents.group_mentioned") {
				continue
			}
			if ok, err := canAccessDocument(app, recipient, d.Id); err != nil {
				return err
			} else if !ok {
				continue
			}
			if err := notify("documents.group_mentioned", recipient.Id, actorID, map[string]any{"groupId": m.ModelID}); err != nil {
				return err
			}
		}
	}

	// Last, everyone who turned on notifications of new documents and was
	// not already notified of a mention.
	editor := d.GetString("lastModifiedById")
	recipients, err := documentRecipients(app, d, "documents.publish", editor)
	if err != nil {
		return err
	}
	for _, r := range recipients {
		if mentioned[r.Id] {
			continue
		}
		if err := notify("documents.publish", r.Id, editor, nil); err != nil {
			return err
		}
	}
	return nil
}

// documentAddUser is DocumentAddUserNotificationsTask: it notifies a user
// given access to a document, unless they own it or already had at least
// that access.
func (t *tasks) documentAddUser(ctx context.Context, app core.App, ev events.Event) error {
	var permission string
	if ev.Changes != nil {
		permission, _ = ev.Changes.Attributes["permission"].(string)
	}
	if permission == "" {
		app.Logger().Info("permission not available in the DocumentAddUserNotificationsTask event", "name", ev.Name, "modelId", ev.ModelID)
		return nil
	}
	recipient := findUser(app, ev.UserID)
	if recipient == nil || isSuspended(app, recipient) || !subscribedTo(recipient, "documents.add_user") {
		return nil
	}

	// Owners receive a notification for being made an owner instead.
	if subscribedTo(recipient, "documents.add_owner") {
		if d, err := app.FindRecordById("documents", ev.DocumentID); err == nil && slices.Contains(d.GetStringSlice("ownerIds"), recipient.Id) {
			return nil
		}
	}

	elevated, err := isElevatedPermission(app, recipient.Id, ev.DocumentID, permission, ev.ModelID)
	if err != nil || !elevated {
		return err
	}
	_, err = createNotification(ctx, app, t.pub, map[string]any{
		"event": "documents.add_user", "userId": ev.UserID, "actorId": ev.ActorID,
		"teamId": ev.TeamID, "documentId": ev.DocumentID, "membershipId": ev.ModelID,
	})
	return err
}

// documentAddOwner is DocumentAddOwnerNotificationsTask: it notifies a user
// made an owner of a document they can read.
func (t *tasks) documentAddOwner(ctx context.Context, app core.App, ev events.Event) error {
	recipient := findUser(app, ev.UserID)
	d, err := documents.Find(app, ev.DocumentID, false)
	if err != nil || recipient == nil || d == nil || isSuspended(app, recipient) ||
		!slices.Contains(d.GetStringSlice("ownerIds"), recipient.Id) || !subscribedTo(recipient, "documents.add_owner") {
		return err
	}
	if ok, err := canAccessDocument(app, recipient, d.Id); err != nil || !ok {
		return err
	}
	_, err = createNotification(ctx, app, t.pub, map[string]any{
		"event": "documents.add_owner", "userId": recipient.Id, "actorId": ev.ActorID,
		"teamId": ev.TeamID, "documentId": d.Id,
	})
	return err
}

// documentAddGroup is DocumentAddGroupNotificationsTask: it schedules
// DocumentAddUserNotificationsTask for each member of the group other than
// the actor, about the group's membership.
func (t *tasks) documentAddGroup(_ context.Context, app core.App, ev events.Event) error {
	ids, err := collections.GroupUserIDs(app, ev.ModelID)
	if err != nil {
		return err
	}
	membershipID, _ := ev.Data["membershipId"].(string)
	for _, id := range ids {
		if id == ev.ActorID {
			continue
		}
		e := withUser(ev, "documents.add_user", id)
		e.ModelID = membershipID
		if err := t.jobs.Enqueue(app, documentAddUserTask, e); err != nil {
			return err
		}
	}
	return nil
}

// collectionCreated is CollectionCreatedNotificationsTask: it tells the
// workspace about a new collection that everyone can see.
func (t *tasks) collectionCreated(ctx context.Context, app core.App, ev events.Event) error {
	c, err := collections.Find(app, ev.CollectionID, false)
	if err != nil || c == nil || c.GetString("permission") == "" {
		return err
	}
	recipients, err := collectionRecipients(app, c, "collections.create")
	if err != nil {
		return err
	}
	for _, r := range recipients {
		if isSuspended(app, r) || r.GetString("email") == "" {
			continue
		}
		_, err := createNotification(ctx, app, t.pub, map[string]any{
			"event": "collections.create", "userId": r.Id, "outlineCollectionId": c.Id,
			"actorId": c.GetString("createdById"), "teamId": c.GetString("teamId"),
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// collectionAddUser is CollectionAddUserNotificationsTask: it notifies a
// user given access to a collection, unless they own it.
func (t *tasks) collectionAddUser(ctx context.Context, app core.App, ev events.Event) error {
	recipient := findUser(app, ev.UserID)
	if recipient == nil {
		return nil
	}

	// Owners receive a notification for being made an owner instead.
	if subscribedTo(recipient, "collections.add_owner") {
		if c, err := app.FindRecordById("collections", ev.CollectionID); err == nil && slices.Contains(c.GetStringSlice("ownerIds"), recipient.Id) {
			return nil
		}
	}
	if isSuspended(app, recipient) || !subscribedTo(recipient, "collections.add_user") {
		return nil
	}
	_, err := createNotification(ctx, app, t.pub, map[string]any{
		"event": "collections.add_user", "userId": ev.UserID, "actorId": ev.ActorID,
		"teamId": ev.TeamID, "outlineCollectionId": ev.CollectionID,
	})
	return err
}

// collectionAddOwner is CollectionAddOwnerNotificationsTask: it notifies a
// user made an owner of a collection they can read.
func (t *tasks) collectionAddOwner(ctx context.Context, app core.App, ev events.Event) error {
	recipient := findUser(app, ev.UserID)
	if recipient == nil || isSuspended(app, recipient) || !subscribedTo(recipient, "collections.add_owner") {
		return nil
	}
	if c, err := ownedCollection(app, recipient, ev.CollectionID); err != nil || c == nil {
		return err
	}
	_, err := createNotification(ctx, app, t.pub, map[string]any{
		"event": "collections.add_owner", "userId": recipient.Id, "actorId": ev.ActorID,
		"teamId": ev.TeamID, "outlineCollectionId": ev.CollectionID,
	})
	return err
}

// groupUserEvents are the notification types of group membership events.
// Additions and removals share the groups.add_user setting.
var groupUserEvents = []string{"groups.add_user", "groups.remove_user"}

// groupUser is GroupUserNotificationsTask: it notifies a user added to or
// removed from a group by someone else, unless the group is managed by an
// external provider. Their unread notifications about the group go first,
// so only the latest change shows.
func (t *tasks) groupUser(ctx context.Context, app core.App, ev events.Event) error {
	if !slices.Contains(groupUserEvents, ev.Name) {
		return nil
	}
	if err := t.deleteUnreadGroupNotifications(ctx, app, ev); err != nil {
		return err
	}
	recipient := findUser(app, ev.UserID)
	if recipient == nil || isSuspended(app, recipient) || !subscribedTo(recipient, "groups.add_user") {
		return nil
	}

	// Memberships of externally managed groups only change through sync.
	g := findLive(app, "groups", ev.ModelID)
	if g == nil || g.GetString("externalId") != "" {
		return nil
	}
	_, err := createNotification(ctx, app, t.pub, map[string]any{
		"event": ev.Name, "userId": ev.UserID, "actorId": ev.ActorID,
		"teamId": ev.TeamID, "groupId": g.Id,
	})
	return err
}

// deleteUnreadGroupNotifications deletes the user's unread membership
// notifications of the group, audited as the event's actor.
func (t *tasks) deleteUnreadGroupNotifications(ctx context.Context, app core.App, ev events.Event) error {
	ctx = reqctx.WithEvent(actorContext(ctx, findUser(app, ev.ActorID), ev), reqctx.EventOptions{Name: "delete"})
	return app.RunInTransaction(func(tx core.App) error {
		var ns []*core.Record
		err := tx.RecordQuery(notificationsName).AndWhere(dbx.HashExp{
			"event": list.ToInterfaceSlice(groupUserEvents), "userId": ev.UserID, "groupId": ev.ModelID, "viewedAt": "",
		}).All(&ns)
		if err != nil {
			return err
		}
		for _, n := range ns {
			if err := tx.DeleteWithContext(ctx, n); err != nil {
				return err
			}
		}
		return nil
	})
}

// --- Subscription tasks ----------------------------------------------------

// collectionSubscriptionAddOwner is CollectionSubscriptionAddOwnerTask: it
// subscribes a new owner to the collection's documents, unless they
// unsubscribed before.
func (t *tasks) collectionSubscriptionAddOwner(ctx context.Context, app core.App, ev events.Event) error {
	user := findUser(app, ev.UserID)
	if user == nil || isSuspended(app, user) {
		return nil
	}
	c, err := ownedCollection(app, user, ev.CollectionID)
	if err != nil || c == nil {
		return err
	}
	_, err = Subscribe(actorContext(ctx, user, ev), app, Target{CollectionID: c.Id}, false)
	return err
}

// documentSubscriptionAddOwner is DocumentSubscriptionAddOwnerTask: it
// subscribes a new owner to the document, unless they unsubscribed before.
func (t *tasks) documentSubscriptionAddOwner(ctx context.Context, app core.App, ev events.Event) error {
	user := findUser(app, ev.UserID)
	if user == nil || isSuspended(app, user) {
		return nil
	}
	d, err := documents.Find(app, ev.DocumentID, false)
	if err != nil || d == nil || !slices.Contains(d.GetStringSlice("ownerIds"), user.Id) {
		return err
	}
	if ok, err := canAccessDocument(app, user, d.Id); err != nil || !ok {
		return err
	}
	_, err = Subscribe(actorContext(ctx, user, ev), app, Target{DocumentID: d.Id}, false)
	return err
}

// collectionSubscriptionRemoveUser is CollectionSubscriptionRemoveUserTask:
// it deletes the subscription to the collection of a user who can no longer
// read it.
func (t *tasks) collectionSubscriptionRemoveUser(ctx context.Context, app core.App, ev events.Event) error {
	user := findUser(app, ev.UserID)
	if user == nil {
		return nil
	}
	actor, c, err := loadCollection(app, user, ev.CollectionID)
	if err != nil {
		return err
	}
	if c != nil && policy.CanCollection(actor, "read", c) {
		return nil
	}
	return unsubscribe(ctx, app, user, ev, Target{CollectionID: ev.CollectionID})
}

// documentSubscriptionRemoveUser is DocumentSubscriptionRemoveUserTask: it
// deletes the subscription to the document of a user who can no longer
// read it.
func (t *tasks) documentSubscriptionRemoveUser(ctx context.Context, app core.App, ev events.Event) error {
	user := findUser(app, ev.UserID)
	if user == nil {
		return nil
	}
	if ok, err := canAccessDocument(app, user, ev.DocumentID); err != nil || ok {
		return err
	}
	return unsubscribe(ctx, app, user, ev, Target{DocumentID: ev.DocumentID})
}

// --- Helpers -----------------------------------------------------------------

// actorContext is createContext({ user, authType, ip }) in a task: the user
// acts, with the event's auth type and ip. A nil user leaves the actor
// empty.
func actorContext(ctx context.Context, user *core.Record, ev events.Event) context.Context {
	a := reqctx.Actor{AuthType: ev.AuthType, IP: ev.IP}
	if user != nil {
		a.UserID, a.TeamID = user.Id, user.GetString("teamId")
	}
	return reqctx.WithActor(ctx, a)
}

// subscribeAll is subscribeUsersToDocument: it subscribes each user to the
// document as themselves, in one transaction, respecting opt-outs.
func subscribeAll(ctx context.Context, app core.App, users []*core.Record, d *core.Record, ev events.Event) error {
	if len(users) == 0 {
		return nil
	}
	return app.RunInTransaction(func(tx core.App) error {
		for _, u := range users {
			if _, err := Subscribe(actorContext(ctx, u, ev), tx, Target{DocumentID: d.Id}, false); err != nil {
				return err
			}
		}
		return nil
	})
}

// unsubscribe deletes the user's live subscription to the target, audited
// as the user.
func unsubscribe(ctx context.Context, app core.App, user *core.Record, ev events.Event, t Target) error {
	ctx = reqctx.WithEvent(actorContext(ctx, user, ev), reqctx.EventOptions{Name: "delete"})
	return app.RunInTransaction(func(tx core.App) error {
		sub, err := find(tx, t, user.Id, false)
		if err != nil || sub == nil {
			return err
		}
		return softDelete(ctx, tx, sub)
	})
}

// ownedCollection returns the collection when the user owns it and may read
// it, or nil.
func ownedCollection(app core.App, user *core.Record, id string) (*policy.Collection, error) {
	actor, c, err := loadCollection(app, user, id)
	if err != nil || c == nil || !slices.Contains(c.GetStringSlice("ownerIds"), user.Id) || !policy.CanCollection(actor, "read", c) {
		return nil, err
	}
	return c, nil
}

// findLive returns the record of a paranoid model that is not deleted, or
// nil.
func findLive(app core.App, collection, id string) *core.Record {
	rec, err := app.FindFirstRecordByFilter(collection, "id = {:id} && deletedAt = ''", dbx.Params{"id": id})
	if err != nil {
		return nil
	}
	return rec
}
