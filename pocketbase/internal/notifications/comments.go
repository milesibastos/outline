package notifications

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// This file ports the comment and reaction notification tasks and the
// NotificationHelper recipients they use.

// subscriberRecipients is getDocumentNotificationRecipients for the events
// other than documents.publish: the users other than the actor subscribed
// to the document or to its collection, unless they opted out of the
// document after subscribing to the collection, who are not suspended, want
// the notification and may read the document.
func subscriberRecipients(app core.App, r *readers, eventType, actorID string) ([]*core.Record, error) {
	if !r.team.GetDateTime("suspendedAt").IsZero() {
		return nil, nil
	}
	d := r.doc
	type sub struct {
		UserID    string         `db:"userId"`
		UpdatedAt types.DateTime `db:"updatedAt"`
	}
	subscribers := func(where dbx.HashExp) ([]sub, error) {
		var subs []sub
		where["s.event"] = SubscriptionType
		where["s.deletedAt"] = ""
		err := app.DB().Select("s.userId", "s.updatedAt").From(subscriptionsName+" s").
			InnerJoin("users u", dbx.NewExp("u.id = s.userId AND u.deletedAt = ''")).
			Where(where).AndWhere(dbx.Not(dbx.HashExp{"s.userId": actorID})).
			OrderBy("s.createdAt ASC").All(&subs)
		return subs, err
	}

	var ids []string
	if collectionID := d.GetString("outlineCollectionId"); collectionID != "" {
		collectionSubs, err := subscribers(dbx.HashExp{"s.outlineCollectionId": collectionID})
		if err != nil {
			return nil, err
		}

		// A document opt-out wins over an older collection subscription.
		optOuts, err := documentOptOuts(app, d.Id)
		if err != nil {
			return nil, err
		}
		for _, s := range collectionSubs {
			if at, ok := optOuts[s.UserID]; !ok || !at.After(s.UpdatedAt) {
				ids = append(ids, s.UserID)
			}
		}
	}
	documentSubs, err := subscribers(dbx.HashExp{"s.documentId": d.Id})
	if err != nil {
		return nil, err
	}
	for _, s := range documentSubs {
		ids = append(ids, s.UserID)
	}

	users, err := usersByID(app, list.ToUniqueStringSlice(ids))
	if err != nil {
		return nil, err
	}
	return r.filter(users, func(u *core.Record) bool {
		return u.GetDateTime("suspendedAt").IsZero() && subscribedTo(u, eventType)
	})
}

// documentOptOuts returns when each user who unsubscribed from the document
// did so.
func documentOptOuts(app core.App, documentID string) (map[string]types.DateTime, error) {
	var rows []struct {
		UserID    string         `db:"userId"`
		DeletedAt types.DateTime `db:"deletedAt"`
	}
	err := app.DB().Select("userId", "deletedAt").From(subscriptionsName).
		Where(dbx.HashExp{"documentId": documentID, "event": SubscriptionType}).
		AndWhere(dbx.Not(dbx.HashExp{"deletedAt": ""})).All(&rows)
	out := make(map[string]types.DateTime, len(rows))
	for _, r := range rows {
		out[r.UserID] = r.DeletedAt
	}
	return out, err
}

// recordIDs returns the records' ids.
func recordIDs(recs []*core.Record) []string {
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i] = r.Id
	}
	return out
}

// usersByID returns the users that are not deleted, in the order of ids.
func usersByID(app core.App, ids []string) ([]*core.Record, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	users, err := app.FindAllRecords("users", dbx.HashExp{"id": list.ToInterfaceSlice(ids), "deletedAt": ""})
	if err != nil {
		return nil, err
	}
	position := make(map[string]int, len(ids))
	for i, id := range ids {
		position[id] = i
	}
	slices.SortFunc(users, func(a, b *core.Record) int { return position[a.Id] - position[b.Id] })
	return users, nil
}

// threadOf returns the comments of the thread started by id: that comment
// and its replies, not deleted.
func threadOf(app core.App, id string) ([]*core.Record, error) {
	return app.FindAllRecords("comments",
		dbx.Or(dbx.HashExp{"id": id}, dbx.HashExp{"parentCommentId": id}), dbx.HashExp{"deletedAt": ""})
}

func commentMentions(c *core.Record) []mention {
	return parseMentions(json.RawMessage(c.GetString("data")))
}

// threadUserIDs returns the authors of the thread's comments, then the users
// mentioned in them.
func threadUserIDs(thread []*core.Record) []string {
	var authors, mentioned []string
	for _, c := range thread {
		authors = append(authors, c.GetString("createdById"))
		for _, m := range commentMentions(c) {
			if m.Type == "user" {
				mentioned = append(mentioned, m.ModelID)
			}
		}
	}
	return slices.Concat(authors, mentioned)
}

// commentNotification is a new notification of event about a comment on
// the document.
func (r *readers) commentNotification(event, userID, actorID, commentID string) notification {
	return notification{
		Event: event, UserID: userID, ActorID: actorID,
		TeamID: r.doc.GetString("teamId"), DocumentID: r.doc.Id, CommentID: commentID,
	}
}

// commentRecipients is getCommentNotificationRecipients: for a reply, the
// authors of the thread and the users mentioned in it; for a new thread,
// the document's subscribers. Either way, other than the actor, wanting the
// notification, not suspended, who have not viewed the document since the
// comment and may read it.
func commentRecipients(app core.App, r *readers, c *core.Record, actorID string) ([]*core.Record, error) {
	var users []*core.Record
	if parentID := c.GetString("parentCommentId"); parentID != "" {
		thread, err := threadOf(app, parentID)
		if err != nil {
			return nil, err
		}
		ids := threadUserIDs(thread)
		unsubscribed, err := unsubscribedFromThread(app, r.doc.Id, thread)
		if err != nil {
			return nil, err
		}
		ids = slices.DeleteFunc(list.ToUniqueStringSlice(ids), func(id string) bool { return id == actorID || unsubscribed[id] })
		if users, err = usersByID(app, ids); err != nil {
			return nil, err
		}
		users = slices.DeleteFunc(users, func(u *core.Record) bool {
			return u.GetString("teamId") != r.doc.GetString("teamId") || !subscribedTo(u, "comments.create")
		})
	} else {
		var err error
		if users, err = subscriberRecipients(app, r, "comments.create", actorID); err != nil {
			return nil, err
		}
	}
	if len(users) == 0 || !r.team.GetDateTime("suspendedAt").IsZero() {
		return nil, nil
	}

	// Recipients who viewed the document since the comment was made do not
	// need a notification.
	var viewed []string
	err := app.DB().Select("userId").From("views").
		Where(dbx.HashExp{"userId": list.ToInterfaceSlice(recordIDs(users)), "documentId": r.doc.Id}).
		AndWhere(dbx.NewExp("updatedAt > {:at}", dbx.Params{"at": c.GetString("createdAt")})).Column(&viewed)
	if err != nil {
		return nil, err
	}
	viewers := map[string]bool{}
	for _, id := range viewed {
		viewers[id] = true
	}
	return r.filter(users, func(u *core.Record) bool {
		return u.GetDateTime("suspendedAt").IsZero() && !viewers[u.Id]
	})
}

// unsubscribedFromThread is getUsersUnsubscribedFromThread: the users who
// unsubscribed from the document and have not written in the thread or
// been mentioned in it since.
func unsubscribedFromThread(app core.App, documentID string, thread []*core.Record) (map[string]bool, error) {
	optOuts, err := documentOptOuts(app, documentID)
	if err != nil || len(optOuts) == 0 {
		return map[string]bool{}, err
	}

	// Mention notifications record when a user was mentioned, including in
	// edits.
	var mentions []struct {
		UserID    string         `db:"userId"`
		CreatedAt types.DateTime `db:"createdAt"`
	}
	err = app.DB().Select("userId", "createdAt").From(notificationsName).Where(dbx.HashExp{
		"event": "comments.mentioned", "userId": list.ToInterfaceSlice(slices.Collect(maps.Keys(optOuts))),
		"commentId": list.ToInterfaceSlice(recordIDs(thread)),
	}).All(&mentions)
	if err != nil {
		return nil, err
	}

	// The latest time each user wrote in the thread or was mentioned in it.
	involved := map[string]types.DateTime{}
	since := func(userID string, at types.DateTime) {
		if at.After(involved[userID]) {
			involved[userID] = at
		}
	}
	for _, c := range thread {
		since(c.GetString("createdById"), c.GetDateTime("createdAt"))
	}
	for _, m := range mentions {
		since(m.UserID, m.CreatedAt)
	}
	out := map[string]bool{}
	for userID, at := range optOuts {
		if !involved[userID].After(at) {
			out[userID] = true
		}
	}
	return out, nil
}

// commentContext loads the event's document and comment, or nils when
// either is missing.
func commentContext(app core.App, ev events.Event) (*readers, *core.Record, error) {
	r, err := documentReaders(app, ev.DocumentID)
	if err != nil || r == nil {
		return nil, nil, err
	}
	c, err := findLive(app, "comments", ev.ModelID)
	if err != nil || c == nil {
		return nil, nil, err
	}
	return r, c, nil
}

// mentionNotifications returns the notifications of the users mentioned in
// a comment who may read the document, the
// GroupMentionedInCommentNotificationsTask events of the groups mentioned,
// and the ids of the users notified. It writes nothing, so that a task can
// read everything it needs before it writes.
func mentionNotifications(app core.App, ev events.Event, r *readers, c *core.Record, mentions []mention) ([]notification, []events.Event, map[string]bool, error) {
	notified := map[string]bool{}
	var ns []notification
	for _, m := range mentions {
		if m.Type != "user" || notified[m.ModelID] || m.ActorID == "" {
			continue
		}
		actorID, err := mentionActor(app, m.ActorID, ev.ActorID)
		if err != nil {
			return nil, nil, nil, err
		}
		recipient, err := findUser(app, m.ModelID)
		if err != nil {
			return nil, nil, nil, err
		}
		if recipient == nil || recipient.Id == actorID || !subscribedTo(recipient, "comments.mentioned") {
			continue
		}
		if ok, err := r.can(recipient); err != nil {
			return nil, nil, nil, err
		} else if ok {
			ns = append(ns, r.commentNotification("comments.mentioned", recipient.Id, actorID, c.Id))
			notified[recipient.Id] = true
		}
	}

	// Each mentioned group's members are notified by a task of its own.
	var groups []events.Event
	for _, m := range mentionsOf(mentions, "group") {
		if ok, err := mentionable(app, m.ModelID); err != nil {
			return nil, nil, nil, err
		} else if !ok {
			continue
		}
		actorID, err := mentionActor(app, m.ActorID, ev.ActorID)
		if err != nil {
			return nil, nil, nil, err
		}
		e := ev
		e.Data = map[string]any{"groupId": m.ModelID, "actorId": actorID}
		groups = append(groups, e)
	}
	return ns, groups, notified, nil
}

// notifyAll creates the notifications and schedules
// GroupMentionedInCommentNotificationsTask for each of groups in one
// transaction, so that a task retried after a failed read does not notify
// anyone twice.
func (t *tasks) notifyAll(ctx context.Context, app core.App, ns []notification, groups []events.Event) error {
	if len(ns) == 0 && len(groups) == 0 {
		return nil
	}
	return app.RunInTransaction(func(tx core.App) error {
		if err := createNotifications(ctx, tx, t.pub, ns...); err != nil {
			return err
		}
		for _, e := range groups {
			if err := t.jobs.Enqueue(tx, groupMentionedTask, e); err != nil {
				return err
			}
		}
		return nil
	})
}

// commentCreated is CommentCreatedNotificationsTask: it subscribes the
// author to the document, notifies the users and groups mentioned, then
// the rest of the thread or the document's subscribers.
func (t *tasks) commentCreated(ctx context.Context, app core.App, ev events.Event) error {
	r, c, err := commentContext(app, ev)
	if err != nil || c == nil {
		return err
	}
	author := c.GetString("createdById")
	u, err := findUser(app, author)
	if err != nil {
		return err
	}
	if u != nil {
		if _, err := Subscribe(actorContext(ctx, u, ev), app, Target{DocumentID: r.doc.Id}, false); err != nil {
			return err
		}
	}
	ns, groups, mentioned, err := mentionNotifications(app, ev, r, c, commentMentions(c))
	if err != nil {
		return err
	}

	// The mention notifications are not saved yet, so the thread's
	// unsubscribed users are worked out without them. That leaves the
	// recipients unchanged: the users they notify are left out below anyway.
	recipients, err := commentRecipients(app, r, c, author)
	if err != nil {
		return err
	}
	for _, u := range recipients {
		if !mentioned[u.Id] {
			ns = append(ns, r.commentNotification("comments.create", u.Id, author, c.Id))
		}
	}
	return t.notifyAll(ctx, app, ns, groups)
}

// commentUpdated is CommentUpdatedNotificationsTask: a resolved thread
// notifies its authors and the users mentioned in it; an edit notifies the
// users and groups newly mentioned.
func (t *tasks) commentUpdated(ctx context.Context, app core.App, ev events.Event) error {
	if ev.Changes != nil {
		previous, ok := ev.Changes.Previous["resolvedAt"]
		if ok && isEmpty(previous) && !isEmpty(ev.Changes.Attributes["resolvedAt"]) {
			return t.commentResolved(ctx, app, ev)
		}
	}
	newIDs, ok := ev.Data["newMentionIds"].([]any)
	if !ok {
		return nil
	}
	r, c, err := commentContext(app, ev)
	if err != nil || c == nil {
		return err
	}
	mentions := slices.DeleteFunc(commentMentions(c), func(m mention) bool { return !slices.Contains(newIDs, any(m.ID)) })
	ns, groups, _, err := mentionNotifications(app, ev, r, c, mentions)
	if err != nil {
		return err
	}
	return t.notifyAll(ctx, app, ns, groups)
}

// commentResolved notifies the authors of a resolved thread and the users
// mentioned in it, other than the resolver and those who unsubscribed from
// the document.
func (t *tasks) commentResolved(ctx context.Context, app core.App, ev events.Event) error {
	r, err := documentReaders(app, ev.DocumentID)
	if err != nil || r == nil {
		return err
	}
	thread, err := threadOf(app, ev.ModelID)
	if err != nil {
		return err
	}
	skip, err := unsubscribedFromThread(app, r.doc.Id, thread)
	if err != nil {
		return err
	}
	skip[ev.ActorID] = true
	ids := slices.DeleteFunc(list.ToUniqueStringSlice(threadUserIDs(thread)), func(id string) bool { return skip[id] })
	users, err := usersByID(app, ids)
	if err != nil {
		return err
	}
	recipients, err := r.filter(users, func(u *core.Record) bool { return subscribedTo(u, "comments.resolve") })
	if err != nil {
		return err
	}
	ns := make([]notification, len(recipients))
	for i, u := range recipients {
		ns[i] = r.commentNotification("comments.resolve", u.Id, ev.ActorID, ev.ModelID)
	}
	return createNotifications(ctx, app, t.pub, ns...)
}

// groupMentionedInComment is GroupMentionedInCommentNotificationsTask: it
// notifies the members of a group mentioned in a comment.
func (t *tasks) groupMentionedInComment(ctx context.Context, app core.App, ev events.Event) error {
	groupID, _ := ev.Data["groupId"].(string)
	actorID, _ := ev.Data["actorId"].(string)
	if ok, err := mentionable(app, groupID); err != nil || !ok {
		return err
	}
	r, err := documentReaders(app, ev.DocumentID)
	if err != nil || r == nil {
		return err
	}
	members, err := groupMembers(app, groupID, actorID, "comments.group_mentioned", r)
	if err != nil {
		return err
	}
	ns := make([]notification, len(members))
	for i, u := range members {
		ns[i] = r.commentNotification("comments.group_mentioned", u.Id, actorID, ev.ModelID)
		ns[i].GroupID = groupID
	}
	return createNotifications(ctx, app, t.pub, ns...)
}

// reactionCreated is ReactionCreatedNotificationsTask: it tells a comment's
// author about a reaction from someone else. A user has one such
// notification per comment, brought back unread for each new reaction.
func (t *tasks) reactionCreated(ctx context.Context, app core.App, ev events.Event) error {
	if ev.Name != "comments.add_reaction" {
		return nil
	}
	r, c, err := commentContext(app, ev)
	if err != nil || c == nil {
		return err
	}
	actor, err := findUser(app, ev.ActorID)
	if err != nil {
		return err
	}
	recipient, err := findUser(app, c.GetString("createdById"))
	if err != nil {
		return err
	}
	if actor == nil || recipient == nil || actor.Id == recipient.Id || !subscribedTo(recipient, "reactions.create") {
		return nil
	}
	if ok, err := r.can(recipient); err != nil || !ok {
		return err
	}
	data := map[string]any{"emoji": ev.Data["emoji"]}

	// The lookup and the write share a transaction, so that reactions from
	// two users at once do not each create a notification.
	return app.RunInTransaction(func(tx core.App) error {
		existing, err := tx.FindFirstRecordByFilter(notificationsName, "event = 'reactions.create' && userId = {:u} && commentId = {:c}",
			dbx.Params{"u": recipient.Id, "c": c.Id})
		if errors.Is(err, sql.ErrNoRows) {
			n := r.commentNotification("reactions.create", recipient.Id, actor.Id, c.Id)
			n.Data = data
			return createNotifications(ctx, tx, t.pub, n)
		}
		if err != nil {
			return err
		}
		existing.Load(map[string]any{"viewedAt": "", "archivedAt": "", "actorId": actor.Id, "data": data})
		return tx.WithContext(reqctx.WithoutEvent(ctx)).SaveNoValidate(existing)
	})
}

// reactionRemoved is ReactionRemovedNotificationsTask: it archives the
// unread notifications of the removed reaction, as the user who reacted.
func (t *tasks) reactionRemoved(ctx context.Context, app core.App, ev events.Event) error {
	if ev.Name != "comments.remove_reaction" {
		return nil
	}
	user, err := findUser(app, ev.ActorID)
	if err != nil || user == nil {
		return err
	}
	ctx = reqctx.WithEvent(actorContext(ctx, user, ev), reqctx.EventOptions{})
	return app.RunInTransaction(func(tx core.App) error {
		var ns []*core.Record
		err := tx.RecordQuery(notificationsName).AndWhere(dbx.HashExp{
			"actorId": ev.ActorID, "commentId": ev.ModelID, "viewedAt": "", "event": "reactions.create",
		}).AndWhere(dbx.NewExp("json_extract([[data]], '$.emoji') = {:emoji}", dbx.Params{"emoji": ev.Data["emoji"]})).All(&ns)
		if err != nil {
			return err
		}
		for _, n := range ns {
			n.Set("archivedAt", types.NowDateTime())
			if err := tx.WithContext(ctx).SaveNoValidate(n); err != nil {
				return err
			}
		}
		return nil
	})
}
