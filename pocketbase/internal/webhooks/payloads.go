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
	"github.com/milesibastos/outline/pocketbase/internal/repo"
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
	model := func(id string, m any) (map[string]any, bool, error) {
		return map[string]any{"id": id, "model": m}, true, nil
	}
	user := func(m *core.Record) any { return present.User(find("users", m.GetString("userId"))) }
	group := func(m *core.Record) (any, error) { return d.group(app, find("groups", m.GetString("groupId"))) }
	teamURL := func() string {
		if t := find("teams", ev.TeamID); t != nil {
			return auth.TeamURL(d.deps.Auth, t)
		}
		return d.deps.Auth.URL
	}

	switch ns, action, _ := strings.Cut(ev.Name, "."); ns {
	case "attachments":
		return model(ev.ModelID, orNil(find("attachments", ev.ModelID), files.Present))

	case "users":
		return model(ev.UserID, orNil(find("users", ev.UserID), present.User))

	case "documents", "collections":
		key, parentID, parentKey := "documentId", ev.DocumentID, "document"
		if ns == "collections" {
			key, parentID, parentKey = "outlineCollectionId", ev.CollectionID, "collection"
		}

		// The document's text is left out of group membership payloads.
		parent := func(withText bool) (any, error) {
			if ns == "collections" {
				return d.collection(ctx, app, find("collections", parentID))
			}
			return d.document(ctx, app, find("documents", parentID), withText)
		}
		switch action {
		case "add_user", "remove_user":
			m := membership(app, "user_permissions", dbx.HashExp{key: parentID, "userId": ev.UserID})
			return related(ev.ModelID, m, present.Membership, parentKey, "user", func(m *core.Record) (any, any, error) {
				p, err := parent(true)
				return p, user(m), err
			})
		case "add_group", "remove_group":
			m := groupMembership(app, ev, key, parentID)
			id := ev.ModelID
			if m != nil {
				id = m.GetString("groupId")
			}
			return related(id, m, present.GroupMembership, parentKey, "group", func(m *core.Record) (any, any, error) {
				p, err := parent(false)
				if err != nil {
					return nil, nil, err
				}
				g, err := group(m)
				return p, g, err
			})
		}
		m, err := parent(true)
		if err != nil {
			return nil, false, err
		}
		if ns == "collections" {
			return model(ev.CollectionID, m)
		}
		return model(ev.DocumentID, m)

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
		return model(ev.ModelID, data)

	case "fileOperations":
		return model(ev.ModelID, orNil(find("file_operations", ev.ModelID), func(r *core.Record) map[string]any {
			return presentFileOperation(app, r)
		}))

	case "comments":
		c := find("comments", ev.ModelID)
		if c == nil {
			return model(ev.ModelID, nil)
		}
		users, err := present.ByID(app, "users", []string{c.GetString("createdById"), c.GetString("resolvedById")})
		if err != nil {
			return nil, false, err
		}
		m := presentComment(c, users)
		m["collectionId"] = nil
		if doc := find("documents", ev.DocumentID); doc != nil {
			m["collectionId"] = present.Nullable(doc.GetString("outlineCollectionId"))
		}
		return model(ev.ModelID, m)

	case "groups":
		if action == "add_user" || action == "remove_user" {
			// Node's event carries the group as modelId; the Go endpoints
			// record the group_users row as the model.
			m := find("group_users", ev.ModelID)
			if m == nil {
				m = membership(app, "group_users", dbx.HashExp{"groupId": ev.ModelID, "userId": ev.UserID})
			}
			id := ev.UserID + "-" + ev.ModelID
			if m != nil {
				id = m.GetString("userId") + "-" + m.GetString("groupId")
			}
			return related(id, m, presentGroupUser, "group", "user", func(m *core.Record) (any, any, error) {
				g, err := group(m)
				return g, user(m), err
			})
		}
		g, err := d.group(app, find("groups", ev.ModelID))
		if err != nil {
			return nil, false, err
		}
		return model(ev.ModelID, g)

	case "integrations":
		return model(ev.ModelID, orNil(find("integrations", ev.ModelID), func(r *core.Record) map[string]any {
			return present.Integration(r, nil)
		}))

	case "teams":
		if action == "update" {
			return model(ev.TeamID, orNil(find("teams", ev.TeamID), func(r *core.Record) map[string]any {
				return presentTeam(app, auth.TeamURL(d.deps.Auth, r), r)
			}))
		}

	case "pins":
		return model(ev.ModelID, orNil(find("pins", ev.ModelID), func(r *core.Record) map[string]any {
			return present.Pin(repo.ToPin(r))
		}))

	case "stars":
		return model(ev.ModelID, orNil(find("stars", ev.ModelID), func(r *core.Record) map[string]any {
			return present.Star(repo.ToStar(r))
		}))

	case "shares":
		return model(ev.ModelID, orNil(find("shares", ev.ModelID), func(r *core.Record) map[string]any {
			return presentShare(app, teamURL(), d.deps.Auth.URL, r)
		}))

	case "webhookSubscriptions":
		s := find(Subscriptions, ev.ModelID)
		if s == nil {
			return model(ev.ModelID, nil)
		}
		out, err := presentSubscriptions(app, d.deps.SecretKey, []*core.Record{s})
		if err != nil {
			return nil, false, err
		}
		delete(out[0], "secret")
		return model(ev.ModelID, out[0])

	case "views":
		return model(ev.ModelID, orNil(find("views", ev.ModelID), func(r *core.Record) map[string]any {
			return presentView(r, find("users", r.GetString("userId")))
		}))
	}
	app.Logger().Warn("DeliverWebhookTask did not handle " + ev.Name)
	return nil, false, nil
}

// orNil presents rec, or null when it does not exist.
func orNil[T any](rec *core.Record, fn func(*core.Record) T) any {
	if rec == nil {
		return nil
	}
	return fn(rec)
}

// related is the payload of a membership event: the membership, and the
// two models it joins under parentKey and childKey, all null when the
// membership no longer exists.
func related(id string, m *core.Record, presentM func(*core.Record) map[string]any, parentKey, childKey string,
	load func(m *core.Record) (parent, child any, err error)) (map[string]any, bool, error) {
	out := map[string]any{"id": id, "model": nil, parentKey: nil, childKey: nil}
	if m == nil {
		return out, true, nil
	}
	var err error
	out["model"] = presentM(m)
	if out[parentKey], out[childKey], err = load(m); err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// membership finds a membership row, deleted ones included.
func membership(app core.App, table string, where dbx.HashExp) *core.Record {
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
func groupMembership(app core.App, ev events.Event, key, parentID string) *core.Record {
	if id, _ := ev.Data["membershipId"].(string); id != "" {
		if m, err := app.FindRecordById("group_permissions", id); err == nil {
			return m
		}
	}
	if m, err := app.FindRecordById("group_permissions", ev.ModelID); err == nil {
		return m
	}
	return membership(app, "group_permissions", dbx.HashExp{key: parentID, "groupId": ev.ModelID})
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
	return d.presenter(app).Document(ctx, pd, present.DocumentOptions{IncludeText: withText})
}

// presenter renders models as the API's version 3 does for no viewer.
func (d *deliverer) presenter(app core.App) *present.Presenter {
	return &present.Presenter{App: app, Content: d.deps.Content, APIVersion: 3}
}

// collection presents a collection as presentCollection(undefined, c),
// with the default color when it has none.
func (d *deliverer) collection(ctx context.Context, app core.App, c *core.Record) (any, error) {
	if c == nil {
		return nil, nil
	}
	out, err := d.presenter(app).Collection(ctx, c, present.CollectionOptions{})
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
