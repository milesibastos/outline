package notifications

import (
	"context"
	"encoding/json"
	"slices"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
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
	accessRequestTask      = "DocumentAccessRequestNotificationsTask"
	revisionCreatedTask    = "RevisionCreatedNotificationsTask"
	commentCreatedTask     = "CommentCreatedNotificationsTask"
	commentUpdatedTask     = "CommentUpdatedNotificationsTask"
	groupMentionedTask     = "GroupMentionedInCommentNotificationsTask"
	reactionCreatedTask    = "ReactionCreatedNotificationsTask"
	reactionRemovedTask    = "ReactionRemovedNotificationsTask"

	collectionSubscriptionAddOwnerTask   = "CollectionSubscriptionAddOwnerTask"
	collectionSubscriptionRemoveUserTask = "CollectionSubscriptionRemoveUserTask"
	documentSubscriptionAddOwnerTask     = "DocumentSubscriptionAddOwnerTask"
	documentSubscriptionRemoveUserTask   = "DocumentSubscriptionRemoveUserTask"
)

// notificationEvents are the events NotificationsProcessor handles.
var notificationEvents = []string{
	"documents.publish", "revisions.create", "documents.add_user", "documents.add_owner", "documents.add_group",
	"access_requests.create", "collections.create", "collections.add_user", "collections.add_owner",
	"groups.add_user", "groups.remove_user",
	"comments.create", "comments.update", "comments.add_reaction", "comments.remove_reaction",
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
	jobs    queue
	pub     events.Publisher
	content content.Converter
	auth    auth.Config
}

// queue is the job queue: service.Enqueuer, and EnqueueWith to de-duplicate
// jobs by key.
type queue interface {
	service.Enqueuer
	EnqueueWith(app core.App, name string, props any, opts jobs.Options) error
}

type perform = func(ctx context.Context, app core.App, ev events.Event) error

type task struct {
	run  perform
	opts jobs.TaskOptions
}

// RegisterTasks registers NotificationsProcessor and
// DocumentSubscriptionProcessor, which create notifications and
// subscriptions as documents, collections and groups change,
// NotificationsRevokeProcessor, which deletes them when access is lost, and
// their tasks, and EmailsProcessor, which emails new notifications.
// deps.Content reads the text of revisions.
func RegisterTasks(q *jobs.Queue, deps service.Deps) {
	t := &tasks{jobs: q, pub: q, content: deps.Content, auth: deps.Auth}
	for name, def := range t.all() {
		jobs.Define(q, name, def.opts, def.run)
	}
	q.Processor(notificationsProcessor, notificationEvents, t.notifications)
	q.Processor(documentSubscriptionProcessor, subscriptionEvents, t.subscriptions)
	jobs.Define(q, revokeTask, jobs.TaskOptions{Priority: jobs.PriorityBackground}, t.revokeUserNotifications)
	q.Processor(notificationsRevokeProcessor, revokeEvents, t.revoke)
	q.Processor(emailsProcessor, []string{"notifications.create"}, t.emails)
}

// all are the tasks the processors schedule. Notification tasks run at
// background priority.
func (t *tasks) all() map[string]task {
	background := jobs.TaskOptions{Priority: jobs.PriorityBackground}
	return map[string]task{
		documentPublishedTask:  {t.documentPublished, background},
		documentAddUserTask:    {t.documentAddUser, background},
		documentAddOwnerTask:   {t.documentAddOwner, background},
		documentAddGroupTask:   {t.documentAddGroup, background},
		collectionCreatedTask:  {t.collectionCreated, background},
		collectionAddUserTask:  {t.collectionAddUser, background},
		collectionAddOwnerTask: {t.collectionAddOwner, background},
		groupUserTask:          {t.groupUser, background},
		revisionCreatedTask:    {t.revisionCreated, background},
		accessRequestTask:      {t.documentAccessRequest, background},
		commentCreatedTask:     {t.commentCreated, background},
		commentUpdatedTask:     {t.commentUpdated, jobs.TaskOptions{Priority: jobs.PriorityBackground, MaxAttempts: 1}},
		groupMentionedTask:     {t.groupMentionedInComment, background},
		reactionCreatedTask:    {t.reactionCreated, background},
		reactionRemovedTask:    {t.reactionRemoved, background},

		collectionSubscriptionAddOwnerTask:   {t.collectionSubscriptionAddOwner, jobs.TaskOptions{}},
		collectionSubscriptionRemoveUserTask: {t.collectionSubscriptionRemoveUser, jobs.TaskOptions{}},
		documentSubscriptionAddOwnerTask:     {t.documentSubscriptionAddOwner, jobs.TaskOptions{}},
		documentSubscriptionRemoveUserTask:   {t.documentSubscriptionRemoveUser, jobs.TaskOptions{}},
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
	case "revisions.create":
		// Node also schedules ShareSubscriptionNotificationsTask, which is
		// a processor of revisions.create in internal/shares.
		task = revisionCreatedTask
	case "access_requests.create":
		task = accessRequestTask
	case "comments.create":
		task = commentCreatedTask
	case "comments.update":
		task = commentUpdatedTask
	case "comments.add_reaction":
		task = reactionCreatedTask
	case "comments.remove_reaction":
		task = reactionRemovedTask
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
		return t.forGroupUsers(app, ev.ModelID, "", collectionSubscriptionRemoveUserTask, func(id string) events.Event {
			return withUser(ev, "collections.remove_user", id)
		})
	case "documents.remove_user":
		return t.jobs.Enqueue(app, documentSubscriptionRemoveUserTask, ev)
	case "documents.remove_group":
		return t.forGroupUsers(app, ev.ModelID, "", documentSubscriptionRemoveUserTask, func(id string) events.Event {
			return withUser(ev, "documents.remove_user", id)
		})
	case "documents.add_owner":
		return t.jobs.Enqueue(app, documentSubscriptionAddOwnerTask, ev)
	case "collections.add_owner":
		return t.jobs.Enqueue(app, collectionSubscriptionAddOwnerTask, ev)
	}
	return nil
}

// forGroupUsers schedules task, in one transaction, for each member of the
// group other than skipUserID, with the event made for that member.
// Group membership events carry the group's id as modelId, as the modelId
// getters of Node's GroupMembership and GroupUser make them do.
func (t *tasks) forGroupUsers(app core.App, groupID, skipUserID, task string, event func(userID string) events.Event) error {
	ids, err := collections.GroupUserIDs(app, groupID)
	if err != nil {
		return err
	}
	return app.RunInTransaction(func(tx core.App) error {
		for _, id := range ids {
			if id == skipUserID {
				continue
			}
			if err := t.jobs.Enqueue(tx, task, event(id)); err != nil {
				return err
			}
		}
		return nil
	})
}

// withUser returns a copy of the event, renamed, about another user.
func withUser(ev events.Event, name, userID string) events.Event {
	ev.Name, ev.UserID = name, userID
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
	readers, err := documentReaders(app, ev.DocumentID)
	if err != nil || readers == nil {
		return err
	}
	d := readers.doc
	if err := subscribeCollaborators(ctx, app, d, ev); err != nil {
		return err
	}

	base := notification{TeamID: d.GetString("teamId"), DocumentID: d.Id}
	ns, mentioned, err := notifyDocumentMentions(ctx, app, readers, ev, base,
		parseMentions(json.RawMessage(d.GetString("content"))))
	if err != nil {
		return err
	}

	// Last, everyone who turned on notifications of new documents and was
	// not already notified of a mention.
	editor := d.GetString("lastModifiedById")
	recipients, err := publishRecipients(app, readers, editor)
	if err != nil {
		return err
	}
	for _, r := range recipients {
		if !mentioned[r.Id] {
			n := base
			n.Event, n.UserID, n.ActorID = "documents.publish", r.Id, editor
			ns = append(ns, n)
		}
	}
	return createNotifications(ctx, app, t.pub, ns...)
}

// subscribeCollaborators is createSubscriptionsForDocument: it subscribes
// the document's collaborators, respecting opt-outs.
func subscribeCollaborators(ctx context.Context, app core.App, d *core.Record, ev events.Event) error {
	ids := d.GetStringSlice("collaboratorIds")
	if len(ids) == 0 {
		return nil
	}
	var collaborators []*core.Record
	err := app.RecordQuery("users").
		AndWhere(dbx.HashExp{"id": list.ToInterfaceSlice(ids), "deletedAt": ""}).All(&collaborators)
	if err != nil {
		return err
	}
	return subscribeAll(ctx, app, collaborators, d, ev)
}

// notifyDocumentMentions subscribes the users mentioned in the document
// who may read it, and returns their notifications, then those of the
// members of mentioned groups, who are not subscribed, each a copy of base.
// ms are the mentions to handle. It also returns the users notified of a
// mention.
func notifyDocumentMentions(ctx context.Context, app core.App, r *readers, ev events.Event, base notification,
	ms []mention) ([]notification, map[string]bool, error) {
	var ns []notification
	notify := func(event, userID, actorID, groupID string) {
		n := base
		n.Event, n.UserID, n.ActorID, n.GroupID = event, userID, actorID, groupID
		ns = append(ns, n)
	}
	mentioned := map[string]bool{}
	var toSubscribe []*core.Record
	for _, m := range mentionsOf(ms, "user") {
		actorID, err := mentionActor(app, m.ActorID, ev.ActorID)
		if err != nil {
			return nil, nil, err
		}
		recipient, err := findUser(app, m.ModelID)
		if err != nil {
			return nil, nil, err
		}
		if recipient == nil || recipient.Id == actorID {
			continue
		}
		if ok, err := r.can(recipient); err != nil {
			return nil, nil, err
		} else if !ok {
			continue
		}
		toSubscribe = append(toSubscribe, recipient)
		if subscribedTo(recipient, "documents.mentioned") {
			notify("documents.mentioned", recipient.Id, actorID, "")
			mentioned[recipient.Id] = true
		}
	}
	if err := subscribeAll(ctx, app, toSubscribe, r.doc, ev); err != nil {
		return nil, nil, err
	}

	for _, m := range mentionsOf(ms, "group") {
		if ok, err := mentionable(app, m.ModelID); err != nil {
			return nil, nil, err
		} else if !ok {
			continue
		}
		actorID, err := mentionActor(app, m.ActorID, ev.ActorID)
		if err != nil {
			return nil, nil, err
		}
		members, err := groupMembers(app, m.ModelID, actorID, "documents.group_mentioned", r)
		if err != nil {
			return nil, nil, err
		}
		for _, u := range members {
			notify("documents.group_mentioned", u.Id, actorID, m.ModelID)
		}
	}
	return ns, mentioned, nil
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
	recipient, err := activeUser(app, ev.UserID)
	if err != nil || recipient == nil || !subscribedTo(recipient, "documents.add_user") {
		return err
	}
	d, err := documents.Find(app, ev.DocumentID, false)
	if err != nil || d == nil {
		return err
	}

	// Owners receive a notification for being made an owner instead.
	if subscribedTo(recipient, "documents.add_owner") && slices.Contains(d.GetStringSlice("ownerIds"), recipient.Id) {
		return nil
	}

	// Only a membership that raises the user's access is news to them.
	elevated, err := policy.IsElevatedPermission(app, recipient, d, permission, ev.ModelID)
	if err != nil || !elevated {
		return err
	}
	return createNotifications(ctx, app, t.pub, notification{
		Event: "documents.add_user", UserID: ev.UserID, ActorID: ev.ActorID,
		TeamID: ev.TeamID, DocumentID: ev.DocumentID, MembershipID: ev.ModelID,
	})
}

// documentAddOwner is DocumentAddOwnerNotificationsTask: it notifies a user
// made an owner of a document they can read.
func (t *tasks) documentAddOwner(ctx context.Context, app core.App, ev events.Event) error {
	recipient, err := activeUser(app, ev.UserID)
	if err != nil || recipient == nil || !subscribedTo(recipient, "documents.add_owner") {
		return err
	}
	d, err := ownedDocument(app, recipient, ev.DocumentID)
	if err != nil || d == nil {
		return err
	}
	return createNotifications(ctx, app, t.pub, notification{
		Event: "documents.add_owner", UserID: recipient.Id, ActorID: ev.ActorID,
		TeamID: ev.TeamID, DocumentID: d.Id,
	})
}

// documentAddGroup is DocumentAddGroupNotificationsTask: it schedules
// DocumentAddUserNotificationsTask for each member of the group other than
// the actor, about the group's membership.
func (t *tasks) documentAddGroup(_ context.Context, app core.App, ev events.Event) error {
	membershipID, _ := ev.Data["membershipId"].(string)
	return t.forGroupUsers(app, ev.ModelID, ev.ActorID, documentAddUserTask, func(id string) events.Event {
		e := withUser(ev, "documents.add_user", id)
		e.ModelID = membershipID
		return e
	})
}

// collectionCreated is CollectionCreatedNotificationsTask: it tells the
// workspace about a new collection that everyone can see.
func (t *tasks) collectionCreated(ctx context.Context, app core.App, ev events.Event) error {
	c, err := collections.Find(app, ev.CollectionID, false)
	if err != nil || c == nil || c.GetString("permission") == "" {
		return err
	}
	team, err := app.FindRecordById("teams", c.GetString("teamId"))
	if err != nil || !team.GetDateTime("suspendedAt").IsZero() {
		return err
	}
	recipients, err := collectionRecipients(app, c, "collections.create")
	if err != nil {
		return err
	}
	var ns []notification
	for _, r := range recipients {
		if r.GetDateTime("suspendedAt").IsZero() && r.GetString("email") != "" {
			ns = append(ns, notification{
				Event: "collections.create", UserID: r.Id, CollectionID: c.Id,
				ActorID: c.GetString("createdById"), TeamID: c.GetString("teamId"),
			})
		}
	}
	return createNotifications(ctx, app, t.pub, ns...)
}

// collectionAddUser is CollectionAddUserNotificationsTask: it notifies a
// user given access to a collection, unless they own it.
func (t *tasks) collectionAddUser(ctx context.Context, app core.App, ev events.Event) error {
	recipient, err := activeUser(app, ev.UserID)
	if err != nil || recipient == nil || !subscribedTo(recipient, "collections.add_user") {
		return err
	}

	// Owners receive a notification for being made an owner instead.
	if subscribedTo(recipient, "collections.add_owner") {
		c, err := collections.Find(app, ev.CollectionID, false)
		if err != nil {
			return err
		}
		if c != nil && slices.Contains(c.GetStringSlice("ownerIds"), recipient.Id) {
			return nil
		}
	}
	return createNotifications(ctx, app, t.pub, notification{
		Event: "collections.add_user", UserID: ev.UserID, ActorID: ev.ActorID,
		TeamID: ev.TeamID, CollectionID: ev.CollectionID,
	})
}

// collectionAddOwner is CollectionAddOwnerNotificationsTask: it notifies a
// user made an owner of a collection they can read.
func (t *tasks) collectionAddOwner(ctx context.Context, app core.App, ev events.Event) error {
	recipient, err := activeUser(app, ev.UserID)
	if err != nil || recipient == nil || !subscribedTo(recipient, "collections.add_owner") {
		return err
	}
	if c, err := ownedCollection(app, recipient, ev.CollectionID); err != nil || c == nil {
		return err
	}
	return createNotifications(ctx, app, t.pub, notification{
		Event: "collections.add_owner", UserID: recipient.Id, ActorID: ev.ActorID,
		TeamID: ev.TeamID, CollectionID: ev.CollectionID,
	})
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
	if err := deleteUnreadGroupNotifications(ctx, app, ev); err != nil {
		return err
	}
	recipient, err := activeUser(app, ev.UserID)
	if err != nil || recipient == nil || !subscribedTo(recipient, "groups.add_user") {
		return err
	}

	// Memberships of externally managed groups only change through sync.
	g, err := findLive(app, "groups", ev.ModelID)
	if err != nil || g == nil || g.GetString("externalId") != "" {
		return err
	}
	return createNotifications(ctx, app, t.pub, notification{
		Event: ev.Name, UserID: ev.UserID, ActorID: ev.ActorID, TeamID: ev.TeamID, GroupID: g.Id,
	})
}

// deleteUnreadGroupNotifications deletes the user's unread membership
// notifications of the group, audited as the event's actor.
func deleteUnreadGroupNotifications(ctx context.Context, app core.App, ev events.Event) error {
	return app.RunInTransaction(func(tx core.App) error {
		var ns []*core.Record
		err := tx.RecordQuery(notificationsName).AndWhere(dbx.HashExp{
			"event": list.ToInterfaceSlice(groupUserEvents), "userId": ev.UserID, "groupId": ev.ModelID, "viewedAt": "",
		}).All(&ns)
		if err != nil || len(ns) == 0 {
			return err
		}
		actor, err := findUser(tx, ev.ActorID)
		if err != nil {
			return err
		}
		ctx := reqctx.WithEvent(actorContext(ctx, actor, ev), reqctx.EventOptions{Name: "delete"})
		for _, n := range ns {
			if err := tx.WithContext(ctx).Delete(n); err != nil {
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
	user, err := activeUser(app, ev.UserID)
	if err != nil || user == nil {
		return err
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
	user, err := activeUser(app, ev.UserID)
	if err != nil || user == nil {
		return err
	}
	d, err := ownedDocument(app, user, ev.DocumentID)
	if err != nil || d == nil {
		return err
	}
	_, err = Subscribe(actorContext(ctx, user, ev), app, Target{DocumentID: d.Id}, false)
	return err
}

// collectionSubscriptionRemoveUser is CollectionSubscriptionRemoveUserTask:
// it deletes the subscription to the collection of a user who can no longer
// read it.
func (t *tasks) collectionSubscriptionRemoveUser(ctx context.Context, app core.App, ev events.Event) error {
	user, err := findUser(app, ev.UserID)
	if err != nil || user == nil {
		return err
	}
	actor, c, err := loadCollection(app, user, ev.CollectionID)
	if err != nil || (c != nil && policy.CanCollection(actor, "read", c)) {
		return err
	}
	return unsubscribe(ctx, app, user, ev, Target{CollectionID: ev.CollectionID})
}

// documentSubscriptionRemoveUser is DocumentSubscriptionRemoveUserTask: it
// deletes the subscription to the document of a user who can no longer
// read it.
func (t *tasks) documentSubscriptionRemoveUser(ctx context.Context, app core.App, ev events.Event) error {
	user, err := findUser(app, ev.UserID)
	if err != nil || user == nil {
		return err
	}
	d, err := documents.Find(app, ev.DocumentID, false)
	if err != nil {
		return err
	}
	if d != nil {
		if ok, err := canRead(app, user, d); err != nil || ok {
			return err
		}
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

// mentionable reports whether a group's mentions notify its members: a
// deleted group's still do, as in Node.
func mentionable(app core.App, groupID string) (bool, error) {
	g, err := findLive(app, "groups", groupID)
	return err == nil && (g == nil || !g.GetBool("disableMentions")), err
}

// groupMembers returns the members of a mentioned group, other than the
// actor, who want the notification and may read the document, in the order
// of their group permission.
func groupMembers(app core.App, groupID, actorID, eventType string, r *readers) ([]*core.Record, error) {
	var members []*core.Record
	err := app.RecordQuery("users").
		InnerJoin("group_users gu", dbx.NewExp("gu.userId = users.id")).
		AndWhere(dbx.HashExp{"gu.groupId": groupID, "users.deletedAt": ""}).
		AndWhere(dbx.Not(dbx.HashExp{"users.id": actorID})).
		OrderBy("gu.permission ASC").All(&members)
	if err != nil {
		return nil, err
	}
	return r.filter(members, func(u *core.Record) bool { return subscribedTo(u, eventType) })
}

// ownedDocument returns the document when the user owns it and may read
// it, or nil.
func ownedDocument(app core.App, user *core.Record, id string) (*core.Record, error) {
	d, err := documents.Find(app, id, false)
	if err != nil || d == nil || !slices.Contains(d.GetStringSlice("ownerIds"), user.Id) {
		return nil, err
	}
	if ok, err := canRead(app, user, d); err != nil || !ok {
		return nil, err
	}
	return d, nil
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
