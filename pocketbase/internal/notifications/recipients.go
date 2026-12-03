package notifications

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file ports the parts of NotificationHelper, server/utils/permissions
// and the User model that the notification tasks use.

// offByDefault are the notification types that are off for a user without
// a setting (NotificationEventDefaults); every other type is on.
var offByDefault = []string{"documents.publish", "collections.create", "revisions.create"}

// subscribedTo is User.subscribedToEventType: the user's setting for the
// event, which is a boolean or an object of channels (on when set), or the
// default.
func subscribedTo(user *core.Record, eventType string) bool {
	var settings map[string]any
	_ = user.UnmarshalJSONField("notificationSettings", &settings)
	switch v := settings[eventType].(type) {
	case nil:
		return slices.Contains(EventTypes, eventType) && !slices.Contains(offByDefault, eventType)
	case bool:
		return v
	default:
		return true
	}
}

// findLive returns the record of a paranoid model that is not deleted, or
// nil. Ids from document content are not validated, so a bad one is just
// not found. Other errors are returned, so the task is retried rather than
// treating a failed read as a missing record.
func findLive(app core.App, collection, id string) (*core.Record, error) {
	rec, err := app.FindFirstRecordByFilter(collection, "id = {:id} && deletedAt = ''", dbx.Params{"id": id})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

// findUser is User.findByPk: a user that is not deleted, or nil.
func findUser(app core.App, id string) (*core.Record, error) {
	return findLive(app, "users", id)
}

// isSuspended is User.isSuspended: the user or their workspace is
// suspended.
func isSuspended(app core.App, user *core.Record) (bool, error) {
	if !user.GetDateTime("suspendedAt").IsZero() {
		return true, nil
	}
	team, err := app.FindRecordById("teams", user.GetString("teamId"))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !team.GetDateTime("suspendedAt").IsZero(), nil
}

// activeUser returns the user when they exist and are not suspended, or
// nil.
func activeUser(app core.App, id string) (*core.Record, error) {
	u, err := findUser(app, id)
	if err != nil || u == nil {
		return nil, err
	}
	if suspended, err := isSuspended(app, u); err != nil || suspended {
		return nil, err
	}
	return u, nil
}

// mentionActor is mention.actorId ?? event.actorId. The mention's actor
// comes from the document's content, which editors control, so one that
// names no user falls back to the event's actor: a notification with an
// unknown actorId fails validation and, as a task's notifications are
// saved together, would fail every notification of the document.
func mentionActor(app core.App, mentionActorID, eventActorID string) (string, error) {
	if mentionActorID == "" {
		return eventActorID, nil
	}
	_, err := app.FindRecordById("users", mentionActorID)
	if errors.Is(err, sql.ErrNoRows) {
		return eventActorID, nil
	}
	if err != nil {
		return "", err
	}
	return mentionActorID, nil
}

// readers is canUserAccessDocument for one document: whether each user may
// read it, remembered per user. The users are members of the document's
// workspace, so its team is loaded once.
type readers struct {
	app  core.App
	doc  *core.Record
	team *core.Record
	seen map[string]bool
}

func newReaders(app core.App, d *core.Record) (*readers, error) {
	team, err := app.FindRecordById("teams", d.GetString("teamId"))
	if err != nil {
		return nil, err
	}
	return &readers{app: app, doc: d, team: team, seen: map[string]bool{}}, nil
}

// documentReaders is newReaders for the document with the id, or nil when
// it is missing or deleted.
func documentReaders(app core.App, id string) (*readers, error) {
	d, err := documents.Find(app, id, false)
	if err != nil || d == nil {
		return nil, err
	}
	return newReaders(app, d)
}

func (r *readers) can(user *core.Record) (bool, error) {
	// Templates are not Documents in Outline.
	if r.doc.GetBool("template") {
		return false, nil
	}
	if ok, done := r.seen[user.Id]; done {
		return ok, nil
	}
	ok, err := policy.CanDocumentRecord(r.app, policy.NewActor(user, r.team), r.doc, "read")
	if err != nil {
		return false, err
	}
	r.seen[user.Id] = ok
	return ok, nil
}

// filter returns the users that pass keep and may read the document.
func (r *readers) filter(users []*core.Record, keep func(*core.Record) bool) ([]*core.Record, error) {
	var out []*core.Record
	for _, u := range users {
		if keep != nil && !keep(u) {
			continue
		}
		ok, err := r.can(u)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, u)
		}
	}
	return out, nil
}

// canRead is canUserAccessDocument for one user.
func canRead(app core.App, user, d *core.Record) (bool, error) {
	r, err := newReaders(app, d)
	if err != nil {
		return false, err
	}
	return r.can(user)
}

// loadCollection is Collection.findByPk(id, { userId }): the collection
// with the user's memberships on it, or nil, and the user as an actor for
// the policies.
func loadCollection(app core.App, user *core.Record, id string) (*policy.Actor, *policy.Collection, error) {
	rec, err := collections.Find(app, id, false)
	if err != nil || rec == nil {
		return nil, nil, err
	}
	actor, err := policy.ActorFor(app, user)
	if err != nil {
		return nil, nil, err
	}
	c, err := policy.LoadCollection(app, actor, rec)
	return actor, c, err
}

// rank orders permissions as DocumentPermissionPriority and
// CollectionPermissionPriority do. No permission ranks lowest.
func rank(permission string) int {
	return slices.Index(policy.Permissions, permission)
}

func higher(a, b string) string {
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// documentPermission is getDocumentPermission: the user's highest
// permission on the document through its collection and through their user
// or group memberships of the document, leaving out skipMembershipID, or
// "" when they have none.
func documentPermission(app core.App, user, d *core.Record, skipMembershipID string) (string, error) {
	pd, err := policy.LoadDocument(app, policy.NewActor(user, nil), d)
	if err != nil {
		return "", err
	}
	best := ""
	if c := pd.Collection; c != nil {
		viaCollection := c.GetString("permission")
		for _, m := range c.Memberships {
			viaCollection = higher(viaCollection, m.Permission)
		}

		// The collection gives read, or read_write for anything higher.
		switch viaCollection {
		case "", policy.PermissionRead:
			best = viaCollection
		default:
			best = policy.PermissionReadWrite
		}
	}
	for _, m := range pd.Memberships {
		if m.ID != skipMembershipID {
			best = higher(best, m.Permission)
		}
	}
	return best, nil
}

// collectionRecipients is getCollectionNotificationRecipients: the other
// users of the workspace who want notifications of the event.
func collectionRecipients(app core.App, c *core.Record, eventType string) ([]*core.Record, error) {
	users, err := app.FindAllRecords("users", dbx.HashExp{"teamId": c.GetString("teamId"), "deletedAt": ""},
		dbx.Not(dbx.HashExp{"id": c.GetString("createdById")}))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(users, func(u *core.Record) bool { return !subscribedTo(u, eventType) }), nil
}

// publishRecipients is getDocumentNotificationRecipients for
// documents.publish: the users other than the actor who turned that
// notification on and may read the document. The subscriber recipients of
// the other document events come with those events' tasks.
func publishRecipients(app core.App, r *readers, actorID string) ([]*core.Record, error) {
	if !r.team.GetDateTime("suspendedAt").IsZero() {
		return nil, nil
	}
	var users []*core.Record
	err := app.RecordQuery("users").
		AndWhere(dbx.HashExp{"teamId": r.doc.GetString("teamId"), "deletedAt": "", "suspendedAt": ""}).
		AndWhere(dbx.Not(dbx.HashExp{"id": actorID})).
		AndWhere(dbx.NewExp(`json_extract([[notificationSettings]], '$."documents.publish"') = 1`)).
		All(&users)
	if err != nil {
		return nil, err
	}
	return r.filter(users, nil)
}

// mention is a mention node's attributes (MentionAttrs).
type mention struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	ModelID string `json:"modelId"`
	ActorID string `json:"actorId"`
}

// parseMentions is ProsemirrorHelper.parseMentions: the mentions in the
// content in document order, the first of each mention id within its type.
// The tasks parse one type at a time in Node, so a mention of another type
// never hides one, even when both lack an id.
func parseMentions(content json.RawMessage) []mention {
	type node struct {
		Type    string          `json:"type"`
		Attrs   json.RawMessage `json:"attrs"`
		Content []node          `json:"content"`
	}
	var doc node
	if json.Unmarshal(content, &doc) != nil {
		return nil
	}
	var out []mention
	seen := map[[2]string]bool{}
	var walk func(n node)
	walk = func(n node) {
		if n.Type == "mention" {
			var m mention
			if json.Unmarshal(n.Attrs, &m) != nil {
				return
			}
			if key := [2]string{m.Type, m.ID}; !seen[key] {
				seen[key] = true
				out = append(out, m)
			}
			return
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(doc)
	return out
}

// mentionsOf returns the mentions of one type, the first of each mentioned
// model only, as the tasks skip a model they already handled.
func mentionsOf(ms []mention, mentionType string) []mention {
	var out []mention
	seen := map[string]bool{}
	for _, m := range ms {
		if m.Type == mentionType && !seen[m.ModelID] {
			seen[m.ModelID] = true
			out = append(out, m)
		}
	}
	return out
}

// notification is a new notification's fields.
type notification struct {
	Event, UserID, ActorID, TeamID                  string
	DocumentID, CollectionID, GroupID, MembershipID string
	CommentID, AccessRequestID, RevisionID          string
	Data                                            map[string]any
}

// createNotifications is Notification.create for each notification, in one
// transaction: it saves them and publishes notifications.create for each,
// unstored as Event.schedule does, which EmailsProcessor (emails.go) reads.
func createNotifications(ctx context.Context, app core.App, pub events.Publisher, ns ...notification) error {
	if len(ns) == 0 {
		return nil
	}
	return app.RunInTransaction(func(tx core.App) error {
		for _, n := range ns {
			rec, err := records.NewIn(tx, notificationsName)
			if err != nil {
				return err
			}
			rec.Load(map[string]any{
				"event": n.Event, "userId": n.UserID, "actorId": n.ActorID, "teamId": n.TeamID,
				"documentId": n.DocumentID, "outlineCollectionId": n.CollectionID,
				"groupId": n.GroupID, "membershipId": n.MembershipID,
				"commentId": n.CommentID, "accessRequestId": n.AccessRequestID, "revisionId": n.RevisionID,
			})
			if n.Data != nil {
				rec.Set("data", n.Data)
			}
			if err := tx.SaveWithContext(reqctx.WithoutEvent(ctx), rec); err != nil {
				return err
			}
			data := map[string]any{}
			for k, v := range map[string]string{"commentId": n.CommentID, "membershipId": n.MembershipID, "groupId": n.GroupID} {
				if v != "" {
					data[k] = v
				}
			}
			published := reqctx.WithEvent(reqctx.WithActor(ctx, reqctx.Actor{UserID: n.ActorID, TeamID: n.TeamID}),
				reqctx.EventOptions{SkipPersist: true, Data: data})
			if err := events.Record(published, tx, pub, rec, "create", nil); err != nil {
				return err
			}
		}
		return nil
	})
}
