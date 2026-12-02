package webhooks

import (
	"context"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// defaultCollectionColor is colorPalette[0]: collections without a color
// get it in payloads, for backward compatibility.
const defaultCollectionColor = "#4E5C6E"

// ignored are the events DeliverWebhookTask accepts but never delivers.
var ignored = map[string]bool{
	"api_keys.create": true, "api_keys.delete": true,
	"subscriptions.create": true, "subscriptions.delete": true,
	"authenticationProviders.update": true,
	"notifications.create":           true, "notifications.update": true, "notifications.delete": true,
	"access_requests.create":   true,
	"documents.update.delayed": true, "documents.update.debounced": true,
	"documents.add_owner": true, "documents.remove_owner": true,
	"collections.add_owner": true, "collections.remove_owner": true,
	"documents.empty_trash": true,
	"comments.add_reaction": true, "comments.remove_reaction": true,
	"teams.create": true, "teams.delete": true, "teams.destroy": true,
	"userMemberships.update": true,
	"imports.create":         true, "imports.update": true, "imports.processed": true, "imports.delete": true,
	"oauthClients.create": true, "oauthClients.update": true, "oauthClients.delete": true,
	"templates.create": true, "templates.update": true, "templates.delete": true, "templates.restore": true,
	"passkeys.create": true, "passkeys.update": true, "passkeys.delete": true,
}

// payload builds the payload DeliverWebhookTask sends for the event: the
// id of the model and the model as its presenter renders it (null when it
// no longer exists), plus related models for membership events. ok is
// false for events that are not delivered.
func (d *deliverer) payload(ctx context.Context, app core.App, ev events.Event) (out map[string]any, ok bool, err error) {
	if ignored[ev.Name] {
		return nil, false, nil
	}
	find := func(collection, id string) *core.Record {
		if id == "" {
			return nil
		}
		rec, _ := app.FindRecordById(collection, id)
		return rec
	}
	model := func(id string, m any) map[string]any { return map[string]any{"id": id, "model": m} }
	orNil := func(rec *core.Record, fn func(*core.Record) any) any {
		if rec == nil {
			return nil
		}
		return fn(rec)
	}
	teamURL := func() string {
		t := find("teams", ev.TeamID)
		if t == nil {
			return d.deps.Auth.URL
		}
		return auth.TeamURL(d.deps.Auth, t)
	}

	switch ns, action, _ := strings.Cut(ev.Name, "."); ns {
	case "attachments":
		return model(ev.ModelID, orNil(find("attachments", ev.ModelID), func(r *core.Record) any { return files.Present(r) })), true, nil

	case "users":
		return model(ev.UserID, orNil(find("users", ev.UserID), func(r *core.Record) any { return present.User(r) })), true, nil

	case "documents":
		switch action {
		case "add_user", "remove_user":
			m := d.membership(app, "user_permissions", dbx.HashExp{"documentId": ev.DocumentID, "userId": ev.UserID})
			out := model(ev.ModelID, orNil(m, func(r *core.Record) any { return present.Membership(r) }))
			out["document"], out["user"] = nil, nil
			if m != nil {
				if out["document"], err = d.document(ctx, app, find("documents", ev.DocumentID), true); err != nil {
					return nil, false, err
				}
				out["user"] = presentUser(find("users", m.GetString("userId")))
			}
			return out, true, nil
		case "add_group", "remove_group":
			m := d.groupMembership(app, ev, "documentId", ev.DocumentID)
			out := model(groupEventID(ev, m), orNil(m, func(r *core.Record) any { return present.GroupMembership(r) }))
			out["document"], out["group"] = nil, nil
			if m != nil {
				if out["document"], err = d.document(ctx, app, find("documents", ev.DocumentID), false); err != nil {
					return nil, false, err
				}
				if out["group"], err = d.group(app, find("groups", m.GetString("groupId"))); err != nil {
					return nil, false, err
				}
			}
			return out, true, nil
		}
		doc, err := d.document(ctx, app, find("documents", ev.DocumentID), true)
		if err != nil {
			return nil, false, err
		}
		return model(ev.DocumentID, doc), true, nil

	case "revisions":
		var data map[string]any
		if r := find("revisions", ev.ModelID); r != nil {
			if data, err = presentRevision(ctx, app, d.deps.Content, r); err != nil {
				return nil, false, err
			}
		} else {
			data = map[string]any{}
		}
		if doc := find("documents", ev.DocumentID); doc != nil {
			data["collectionId"] = present.Nullable(doc.GetString("outlineCollectionId"))
		}
		return model(ev.ModelID, data), true, nil

	case "fileOperations":
		return model(ev.ModelID, orNil(find("file_operations", ev.ModelID), func(r *core.Record) any { return presentFileOperation(app, r) })), true, nil

	case "collections":
		switch action {
		case "add_user", "remove_user":
			m := d.membership(app, "user_permissions", dbx.HashExp{"outlineCollectionId": ev.CollectionID, "userId": ev.UserID})
			out := model(ev.ModelID, orNil(m, func(r *core.Record) any { return present.Membership(r) }))
			out["collection"], out["user"] = nil, nil
			if m != nil {
				if out["collection"], err = d.collection(ctx, app, find("collections", ev.CollectionID)); err != nil {
					return nil, false, err
				}
				out["user"] = presentUser(find("users", m.GetString("userId")))
			}
			return out, true, nil
		case "add_group", "remove_group":
			m := d.groupMembership(app, ev, "outlineCollectionId", ev.CollectionID)
			out := model(groupEventID(ev, m), orNil(m, func(r *core.Record) any { return present.GroupMembership(r) }))
			out["collection"], out["group"] = nil, nil
			if m != nil {
				if out["collection"], err = d.collection(ctx, app, find("collections", ev.CollectionID)); err != nil {
					return nil, false, err
				}
				if out["group"], err = d.group(app, find("groups", m.GetString("groupId"))); err != nil {
					return nil, false, err
				}
			}
			return out, true, nil
		}
		c, err := d.collection(ctx, app, find("collections", ev.CollectionID))
		if err != nil {
			return nil, false, err
		}
		return model(ev.CollectionID, c), true, nil

	case "comments":
		c := find("comments", ev.ModelID)
		var data any
		if c != nil {
			users, err := present.ByID(app, "users", []string{c.GetString("createdById"), c.GetString("resolvedById")})
			if err != nil {
				return nil, false, err
			}
			m := presentComment(c, users)
			m["collectionId"] = nil
			if doc := find("documents", ev.DocumentID); doc != nil {
				m["collectionId"] = present.Nullable(doc.GetString("outlineCollectionId"))
			}
			data = m
		}
		return model(ev.ModelID, data), true, nil

	case "groups":
		if action == "add_user" || action == "remove_user" {
			m := d.membership(app, "group_users", dbx.HashExp{"groupId": ev.ModelID, "userId": ev.UserID})
			out := model(ev.UserID+"-"+ev.ModelID, orNil(m, func(r *core.Record) any { return presentGroupUser(r) }))
			out["group"], out["user"] = nil, nil
			if m != nil {
				if out["group"], err = d.group(app, find("groups", ev.ModelID)); err != nil {
					return nil, false, err
				}
				out["user"] = presentUser(find("users", ev.UserID))
			}
			return out, true, nil
		}
		g, err := d.group(app, find("groups", ev.ModelID))
		if err != nil {
			return nil, false, err
		}
		return model(ev.ModelID, g), true, nil

	case "integrations":
		return model(ev.ModelID, orNil(find("integrations", ev.ModelID), func(r *core.Record) any { return present.Integration(r, nil) })), true, nil

	case "teams":
		if action == "update" {
			return model(ev.TeamID, orNil(find("teams", ev.TeamID), func(r *core.Record) any { return presentTeam(app, teamURL(), r) })), true, nil
		}

	case "pins":
		return model(ev.ModelID, orNil(find("pins", ev.ModelID), func(r *core.Record) any { return presentStar(r) })), true, nil

	case "stars":
		return model(ev.ModelID, orNil(find("stars", ev.ModelID), func(r *core.Record) any { return presentStar(r) })), true, nil

	case "shares":
		return model(ev.ModelID, orNil(find("shares", ev.ModelID), func(r *core.Record) any { return presentShare(app, teamURL(), r) })), true, nil

	case "webhookSubscriptions":
		var data any
		if s := find(Subscriptions, ev.ModelID); s != nil {
			out, err := presentSubscriptions(app, d.deps.SecretKey, []*core.Record{s})
			if err != nil {
				return nil, false, err
			}
			delete(out[0], "secret")
			data = out[0]
		}
		return model(ev.ModelID, data), true, nil

	case "views":
		return model(ev.ModelID, orNil(find("views", ev.ModelID), func(r *core.Record) any {
			return presentView(r, find("users", r.GetString("userId")))
		})), true, nil
	}
	app.Logger().Warn("DeliverWebhookTask did not handle " + ev.Name)
	return nil, false, nil
}

// membership finds a membership row, deleted ones included.
func (d *deliverer) membership(app core.App, table string, where dbx.HashExp) *core.Record {
	rec := &core.Record{}
	if err := app.RecordQuery(table).AndWhere(where).Limit(1).One(rec); err != nil {
		return nil
	}
	return rec
}

// groupMembership finds the group membership of a collections.*_group or
// documents.*_group event. Node's event carries the group as modelId; the
// Go endpoints record the membership itself as the model and its id in
// data.membershipId, so both are looked up.
func (d *deliverer) groupMembership(app core.App, ev events.Event, key, parentID string) *core.Record {
	if id, _ := ev.Data["membershipId"].(string); id != "" {
		if m, err := app.FindRecordById("group_permissions", id); err == nil {
			return m
		}
	}
	if m, err := app.FindRecordById("group_permissions", ev.ModelID); err == nil {
		return m
	}
	return d.membership(app, "group_permissions", dbx.HashExp{key: parentID, "groupId": ev.ModelID})
}

// groupEventID is the payload id of a group membership event: the group's
// id, as Node's modelId.
func groupEventID(ev events.Event, m *core.Record) string {
	if m != nil {
		return m.GetString("groupId")
	}
	return ev.ModelID
}

// document presents a document as presentDocument(undefined, doc, {
// includeData: true, includeText }) does: with its ProseMirror data, and
// its markdown when withText is set.
func (d *deliverer) document(ctx context.Context, app core.App, doc *core.Record, withText bool) (any, error) {
	if doc == nil {
		return nil, nil
	}
	pd := &policy.Document{Record: doc}
	if c, err := app.FindRecordById("collections", doc.GetString("outlineCollectionId")); err == nil && c.GetDateTime("deletedAt").IsZero() {
		pd.Collection = &policy.Collection{Record: c}
	}
	p := &present.Presenter{App: app, Content: d.deps.Content, APIVersion: 3}
	return p.Document(ctx, pd, present.DocumentOptions{IncludeText: withText})
}

// collection presents a collection as presentCollection(undefined, c),
// with the default color when it has none.
func (d *deliverer) collection(ctx context.Context, app core.App, c *core.Record) (any, error) {
	if c == nil {
		return nil, nil
	}
	p := &present.Presenter{App: app, Content: d.deps.Content, APIVersion: 3}
	out, err := p.Collection(ctx, c, present.CollectionOptions{})
	if err != nil {
		return nil, err
	}
	if out["color"] == nil {
		out["color"] = defaultCollectionColor
	}
	return out, nil
}

func (d *deliverer) group(app core.App, g *core.Record) (any, error) {
	if g == nil {
		return nil, nil
	}
	out, err := present.Groups(app, []*core.Record{g})
	if err != nil {
		return nil, err
	}
	return out[0], nil
}
