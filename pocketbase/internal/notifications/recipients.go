package notifications

import (
	"context"
	"encoding/json"
	"slices"
	"time"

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

// eventDefaults is shared/types NotificationEventDefaults: whether each
// event is on for a user without a setting.
var eventDefaults = map[string]bool{
	"documents.publish": false, "documents.update": true, "collections.create": false,
	"comments.create": true, "comments.resolve": true, "reactions.create": true,
	"revisions.create": false, "documents.mentioned": true, "comments.mentioned": true,
	"documents.group_mentioned": true, "comments.group_mentioned": true,
	"emails.invite_accepted": true, "emails.onboarding": true, "emails.features": true,
	"emails.export_completed": true, "documents.add_user": true, "documents.add_owner": true,
	"collections.add_user": true, "collections.add_owner": true, "groups.add_user": true,
	"groups.remove_user": true, "access_requests.create": true,
}

// subscribedTo is User.subscribedToEventType: the user's setting for the
// event, which is a boolean or an object of channels (on when set), or the
// default.
func subscribedTo(user *core.Record, eventType string) bool {
	var settings map[string]any
	_ = user.UnmarshalJSONField("notificationSettings", &settings)
	switch v := settings[eventType].(type) {
	case nil:
		return eventDefaults[eventType]
	case bool:
		return v
	default:
		return true
	}
}

// isSuspended is User.isSuspended: the user or their workspace is
// suspended.
func isSuspended(app core.App, user *core.Record) bool {
	if !user.GetDateTime("suspendedAt").IsZero() {
		return true
	}
	team, err := app.FindRecordById("teams", user.GetString("teamId"))
	return err == nil && !team.GetDateTime("suspendedAt").IsZero()
}

// findUser is User.findByPk: a user that is not deleted, or nil.
func findUser(app core.App, id string) *core.Record {
	if id == "" {
		return nil
	}
	u, err := app.FindRecordById("users", id)
	if err != nil || !u.GetDateTime("deletedAt").IsZero() {
		return nil
	}
	return u
}

// canAccessDocument is canUserAccessDocument: whether the user may read the
// document.
func canAccessDocument(app core.App, user *core.Record, documentID string) (bool, error) {
	d, err := documents.Find(app, documentID, false)
	if err != nil || d == nil || d.GetBool("template") {
		return false, err
	}
	return policy.CanReadDocument(app, user, d)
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

// permissionPriority is DocumentPermissionPriority and
// CollectionPermissionPriority (they share the values).
var permissionPriority = map[string]int{policy.PermissionAdmin: 2, policy.PermissionReadWrite: 1, policy.PermissionRead: 0}

// documentPermission is getDocumentPermission: the user's highest
// permission on the document through its collection and through user or
// group memberships of the document, leaving out skipMembershipID, or ""
// when they have none.
func documentPermission(app core.App, userID, documentID, skipMembershipID string) (string, error) {
	var perms []string
	user := findUser(app, userID)
	if user == nil {
		return "", nil
	}
	if d, err := documents.Find(app, documentID, false); err != nil {
		return "", err
	} else if d != nil && d.GetString("outlineCollectionId") != "" {
		if _, c, err := loadCollection(app, user, d.GetString("outlineCollectionId")); err != nil {
			return "", err
		} else if c != nil {
			best := c.GetString("permission")
			for _, m := range c.Memberships {
				best = higher(best, m.Permission)
			}
			switch best {
			case "":
			case policy.PermissionRead:
				perms = append(perms, policy.PermissionRead)
			default:
				perms = append(perms, policy.PermissionReadWrite)
			}
		}
	}

	var rows []struct {
		Permission string `db:"permission"`
	}
	skip := dbx.Not(dbx.HashExp{"m.id": skipMembershipID})
	err := app.DB().Select("m.permission").From("user_permissions m").
		Where(dbx.HashExp{"m.userId": userID, "m.documentId": documentID}).AndWhere(skip).
		Union(app.DB().Select("m.permission").From("group_permissions m").
			InnerJoin("group_users gu", dbx.NewExp("gu.groupId = m.groupId")).
			InnerJoin("groups g", dbx.NewExp("g.id = m.groupId AND g.deletedAt = ''")).
			Where(dbx.HashExp{"gu.userId": userID, "m.documentId": documentID, "m.deletedAt": ""}).AndWhere(skip).Build()).
		All(&rows)
	if err != nil {
		return "", err
	}
	for _, r := range rows {
		perms = append(perms, r.Permission)
	}
	best := ""
	for _, p := range perms {
		best = higher(best, p)
	}
	return best, nil
}

// higher returns the higher of two permissions, "" being none.
func higher(a, b string) string {
	if a == "" {
		return b
	}
	if b != "" && permissionPriority[b] > permissionPriority[a] {
		return b
	}
	return a
}

// isElevatedPermission reports whether permission gives the user more access
// to the document than they have without the membership skipMembershipID.
func isElevatedPermission(app core.App, userID, documentID, permission, skipMembershipID string) (bool, error) {
	existing, err := documentPermission(app, userID, documentID, skipMembershipID)
	if err != nil || existing == "" {
		return existing == "", err
	}
	return permissionPriority[existing] < permissionPriority[permission], nil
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

// documentRecipients is getDocumentNotificationRecipients: the users other
// than the actor to notify of a document event who may still read it. For
// documents.publish they are the users who turned that notification on; for
// other events the subscribers of the document and of its collection,
// unless they opted out of the document after subscribing to the
// collection.
func documentRecipients(app core.App, d *core.Record, eventType, actorID string) ([]*core.Record, error) {
	var users []*core.Record
	if eventType == "documents.publish" {
		err := app.RecordQuery("users").
			AndWhere(dbx.HashExp{"teamId": d.GetString("teamId"), "deletedAt": ""}).
			AndWhere(dbx.Not(dbx.HashExp{"id": actorID})).
			AndWhere(dbx.NewExp("json_extract([[notificationSettings]], {:path}) = 1", dbx.Params{"path": `$."` + eventType + `"`})).
			All(&users)
		if err != nil {
			return nil, err
		}
	} else {
		ids, err := subscriberIDs(app, d, actorID)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			if u := findUser(app, id); u != nil {
				users = append(users, u)
			}
		}
	}

	var out []*core.Record
	for _, u := range users {
		if isSuspended(app, u) || !subscribedTo(u, eventType) {
			continue
		}
		ok, err := canAccessDocument(app, u, d.Id)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, u)
		}
	}
	return out, nil
}

// subscriberIDs returns the users, other than the actor, subscribed to the
// document or its collection, each once, collection subscribers first. A
// document opt-out newer than the collection subscription wins.
func subscriberIDs(app core.App, d *core.Record, actorID string) ([]string, error) {
	type sub struct {
		UserID    string `db:"userId"`
		UpdatedAt string `db:"updatedAt"`
		DeletedAt string `db:"deletedAt"`
	}
	query := func(where dbx.HashExp) ([]sub, error) {
		var subs []sub
		err := app.DB().Select("userId", "updatedAt", "deletedAt").From(subscriptionsName).
			Where(where).AndWhere(dbx.HashExp{"event": SubscriptionType}).
			AndWhere(dbx.Not(dbx.HashExp{"userId": actorID})).
			OrderBy("createdAt ASC").All(&subs)
		return subs, err
	}
	var ids []string
	if c := d.GetString("outlineCollectionId"); c != "" {
		collectionSubs, err := query(dbx.HashExp{"outlineCollectionId": c, "deletedAt": ""})
		if err != nil {
			return nil, err
		}
		optOuts := map[string]string{}
		if len(collectionSubs) > 0 {
			deleted, err := query(dbx.HashExp{"documentId": d.Id})
			if err != nil {
				return nil, err
			}
			for _, s := range deleted {
				if s.DeletedAt != "" {
					optOuts[s.UserID] = s.DeletedAt
				}
			}
		}
		for _, s := range collectionSubs {
			if at, ok := optOuts[s.UserID]; ok && laterThan(at, s.UpdatedAt) {
				continue
			}
			ids = append(ids, s.UserID)
		}
	}
	documentSubs, err := query(dbx.HashExp{"documentId": d.Id, "deletedAt": ""})
	if err != nil {
		return nil, err
	}
	for _, s := range documentSubs {
		if !slices.Contains(ids, s.UserID) {
			ids = append(ids, s.UserID)
		}
	}
	return ids, nil
}

// laterThan compares two stored dates.
func laterThan(a, b string) bool {
	ta, errA := time.Parse("2006-01-02 15:04:05.000Z", a)
	tb, errB := time.Parse("2006-01-02 15:04:05.000Z", b)
	return errA == nil && errB == nil && ta.After(tb)
}

// mention is a mention node's attributes (MentionAttrs).
type mention struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	ModelID string `json:"modelId"`
	ActorID string `json:"actorId"`
}

// parseMentions is ProsemirrorHelper.parseMentions for one mention type:
// the mentions in the content, each mention node once, in document order.
func parseMentions(content json.RawMessage, mentionType string) []mention {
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
	seen := map[string]bool{}
	var walk func(n node)
	walk = func(n node) {
		if n.Type == "mention" {
			var m mention
			if json.Unmarshal(n.Attrs, &m) == nil && m.Type == mentionType && !seen[m.ID] {
				seen[m.ID] = true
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

// createNotification is Notification.create: it saves the notification and
// publishes notifications.create (not stored, as Event.schedule), which
// the email processor (F6.2) reads.
func createNotification(ctx context.Context, app core.App, pub events.Publisher, fields map[string]any) (*core.Record, error) {
	n, err := records.NewIn(app, notificationsName)
	if err != nil {
		return nil, err
	}
	n.Load(fields)
	err = app.RunInTransaction(func(tx core.App) error {
		if err := tx.SaveWithContext(reqctx.WithoutEvent(ctx), n); err != nil {
			return err
		}
		data := map[string]any{}
		for _, k := range []string{"commentId", "membershipId", "groupId"} {
			if v := n.GetString(k); v != "" {
				data[k] = v
			}
		}
		return pub.Publish(tx, events.Event{
			Name:         "notifications.create",
			ModelID:      n.Id,
			UserID:       n.GetString("userId"),
			TeamID:       n.GetString("teamId"),
			ActorID:      n.GetString("actorId"),
			DocumentID:   n.GetString("documentId"),
			CollectionID: n.GetString("outlineCollectionId"),
			Data:         data,
			CreatedAt:    time.Now().UTC(),
		})
	})
	return n, err
}
