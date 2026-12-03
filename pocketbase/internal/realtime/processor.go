package realtime

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Processor is WebsocketsProcessor: it turns events into live updates.
type Processor struct {
	Hub     *Hub
	Content content.Converter
	// Auth has the deployed URL, for share and team URLs.
	Auth auth.Config
}

// Events are the events WebsocketsProcessor sends live updates for.
var Events = []string{
	"templates.create", "templates.update", "templates.restore",
	"templates.delete", "documents.create", "documents.publish",
	"documents.restore", "documents.unpublish", "documents.unarchive",
	"documents.permanent_delete", "documents.archive", "documents.delete",
	"documents.update", "documents.move", "documents.add_user",
	"documents.remove_user", "documents.add_group", "documents.remove_group",
	"collections.create", "collections.update", "collections.delete",
	"collections.archive", "collections.restore", "collections.move",
	"collections.add_user", "collections.remove_user", "collections.add_group",
	"collections.remove_group", "fileOperations.create",
	"fileOperations.update", "imports.create", "imports.update", "pins.create",
	"pins.update", "pins.delete", "shares.create", "shares.update",
	"shares.revoke", "comments.create", "comments.update", "comments.delete",
	"comments.add_reaction", "comments.remove_reaction", "notifications.create",
	"notifications.update", "notifications.delete", "stars.delete",
	"subscriptions.delete", "stars.create", "stars.update", "groups.create",
	"groups.update", "groups.add_user", "groups.remove_user", "groups.delete",
	"subscriptions.create", "teams.update", "users.update", "users.promote",
	"users.demote", "users.signout", "users.suspend", "users.delete",
	"userMemberships.update",
}

// Register sends live updates for the app's events: subscriptions to the
// Topic are authenticated with deps.Auth, and every event published to the
// queue is processed as WebsocketsProcessor does.
func Register(app core.App, queue *jobs.Queue, deps service.Deps) *Hub {
	hub := NewHub(app, deps.Auth)
	p := &Processor{Hub: hub, Content: deps.Content, Auth: deps.Auth}
	queue.Processor("WebsocketsProcessor", Events, p.Perform)
	return hub
}

// Perform sends the live updates of one event, when anyone is listening. Records that are already
// gone send nothing, as in the Node processor. Other failures are logged
// and not retried: a late live update is worse than none, and the web app
// refetches what it shows when it reconnects.
func (p *Processor) Perform(ctx context.Context, app core.App, ev events.Event) error {
	if !p.Hub.Active() {
		return nil
	}
	if err := p.perform(ctx, app, ev); err != nil && !errors.Is(err, sql.ErrNoRows) {
		app.Logger().Error("Failed to send live updates", "event", ev.Name, "modelId", ev.ModelID, "error", err)
	}
	return nil
}

func (p *Processor) perform(ctx context.Context, app core.App, ev events.Event) error {
	h := p.Hub
	switch ev.Name {
	case "templates.create", "templates.update", "templates.restore":
		t, err := app.FindRecordById("documents", ev.ModelID)
		if err != nil {
			return err
		}
		return h.Emit(templateChannels(app, ev, t), nil, "entities", map[string]any{
			"event":               ev.Name,
			"invalidatedPolicies": []string{t.Id},
			"templateIds":         []any{descriptor(t)},
		})

	case "templates.delete":
		return h.Emit([]string{teamRoom(ev.TeamID)}, nil, "entities", map[string]any{
			"event": ev.Name, "modelId": ev.ModelID,
		})

	case "documents.create", "documents.publish", "documents.restore":
		doc, err := app.FindRecordById("documents", ev.DocumentID)
		if err != nil {
			return err
		}
		if ev.Name == "documents.create" && ev.Data["source"] == "import" {
			return nil
		}
		channels, err := documentChannels(app, ev, doc)
		if err != nil {
			return err
		}
		collectionIDs := []any{}
		if c := findCollection(app, doc.GetString("outlineCollectionId"), false); c != nil {
			collectionIDs = append(collectionIDs, descriptor(c))
		}
		invalidated := []string{doc.Id}
		if ev.Name == "documents.create" {
			invalidated = []string{}
		}
		return h.Emit(channels, nil, "entities", map[string]any{
			"event":               ev.Name,
			"invalidatedPolicies": invalidated,
			"documentIds":         []any{descriptor(doc)},
			"collectionIds":       collectionIDs,
		})

	case "documents.unpublish":
		doc, err := app.FindRecordById("documents", ev.DocumentID)
		if err != nil {
			return err
		}
		data, err := p.presentDocument(ctx, app, doc)
		if err != nil {
			return err
		}
		channels, err := documentChannels(app, ev, doc)
		if err != nil {
			return err
		}
		channels = append(channels, userRoom(doc.GetString("createdById")))

		// A draft detached from its collection has the collection only in
		// the previous attributes.
		collectionID := ev.CollectionID
		if collectionID == "" {
			collectionID, _ = changed(ev, false, "outlineCollectionId").(string)
		}
		if err := h.Emit(channels, nil, ev.Name, map[string]any{"document": data, "collectionId": collectionID}); err != nil {
			return err
		}
		// Other collection members only receive the id, to remove the draft.
		return h.Emit([]string{collectionRoom(collectionID)}, channels, ev.Name, map[string]any{
			"document": map[string]any{"id": doc.Id}, "collectionId": collectionID,
		})

	case "documents.unarchive":
		srcID, _ := changed(ev, false, "outlineCollectionId").(string)
		if srcID == "" {
			srcID = ev.CollectionID
		}
		doc, err := app.FindRecordById("documents", ev.DocumentID)
		if err != nil {
			return err
		}
		src := findCollection(app, srcID, true)
		if src == nil {
			return nil
		}
		channels, err := documentChannels(app, ev, doc)
		if err != nil {
			return err
		}
		channels = append(channels, collectionChannels(ev, src)...)
		collectionIDs := []any{}
		if dest := findCollection(app, doc.GetString("outlineCollectionId"), false); dest != nil && dest.Id != src.Id {
			collectionIDs = append(collectionIDs, descriptor(dest))
		}
		collectionIDs = append(collectionIDs, descriptor(src))
		return h.Emit(channels, nil, "entities", map[string]any{
			"event":               ev.Name,
			"invalidatedPolicies": []string{doc.Id},
			"documentIds":         []any{descriptor(doc)},
			"collectionIds":       collectionIDs,
		})

	case "documents.permanent_delete":
		// The document is gone, so its channels cannot be resolved: the id
		// goes to the whole team.
		return h.Emit([]string{teamRoom(ev.TeamID)}, nil, ev.Name, map[string]any{"modelId": ev.DocumentID})

	case "documents.archive", "documents.delete", "documents.update":
		doc, err := app.FindRecordById("documents", ev.DocumentID)
		if err != nil {
			return err
		}
		data, err := p.presentDocument(ctx, app, doc)
		if err != nil {
			return err
		}
		channels, err := documentChannels(app, ev, doc)
		if err != nil {
			return err
		}
		return h.Emit(channels, nil, ev.Name, data)

	case "documents.move":
		documentIDs := stringSlice(ev.Data["documentIds"])
		collectionIDs := stringSlice(ev.Data["collectionIds"])
		// Documents are invalidated in the source and destination
		// collections, whose members may have lost access to them.
		var channels []string
		for _, id := range collectionIDs {
			channels = append(channels, collectionRoom(id))
		}
		channels = append(channels, collectionRoom(ev.CollectionID))
		docs, err := app.FindRecordsByIds("documents", documentIDs)
		if err != nil {
			return err
		}
		for _, doc := range docs {
			if err := h.Emit(channels, nil, "entities", map[string]any{
				"event":               ev.Name,
				"invalidatedPolicies": []string{doc.Id},
				"documentIds":         []any{descriptor(doc)},
			}); err != nil {
				return err
			}
		}
		collections, err := app.FindRecordsByIds("collections", collectionIDs)
		if err != nil {
			return err
		}
		for _, c := range collections {
			if !c.GetDateTime("deletedAt").IsZero() {
				continue
			}
			if err := h.Emit([]string{collectionRoom(c.Id)}, nil, "entities", map[string]any{
				"event": ev.Name, "collectionIds": []any{descriptor(c)},
			}); err != nil {
				return err
			}
		}
		return nil

	case "documents.add_user":
		doc, err := activeDocument(app, ev.DocumentID)
		if err != nil {
			return err
		}
		m, err := app.FindRecordById("user_permissions", ev.ModelID)
		if err != nil {
			return err
		}
		channels, err := documentChannels(app, ev, doc)
		if err != nil {
			return err
		}
		return h.Emit(channels, nil, ev.Name, present.Membership(m))

	case "documents.remove_user":
		doc, err := activeDocument(app, ev.DocumentID)
		if err != nil {
			return err
		}
		channels, err := documentChannels(app, ev, doc)
		if err != nil {
			return err
		}
		return h.Emit(append(channels, userRoom(ev.UserID)), nil, ev.Name, map[string]any{
			"id": ev.ModelID, "userId": ev.UserID, "documentId": ev.DocumentID,
		})

	case "documents.add_group":
		doc, err := activeDocument(app, ev.DocumentID)
		if err != nil {
			return err
		}
		m, err := app.FindRecordById("group_permissions", dataString(ev, "membershipId"))
		if err != nil {
			return err
		}
		channels, err := documentChannels(app, ev, doc)
		if err != nil {
			return err
		}
		return h.Emit(channels, nil, ev.Name, present.GroupMembership(m))

	case "documents.remove_group":
		doc, err := activeDocument(app, ev.DocumentID)
		if err != nil {
			return err
		}
		if _, err := app.FindRecordById("groups", ev.ModelID); err != nil {
			return err
		}
		channels, err := documentChannels(app, ev, doc)
		if err != nil {
			return err
		}
		return h.Emit(append(channels, groupRoom(ev.ModelID)), nil, ev.Name, map[string]any{
			"id": dataString(ev, "membershipId"), "groupId": ev.ModelID, "documentId": ev.DocumentID,
		})

	case "collections.create":
		c, err := app.FindRecordById("collections", ev.CollectionID)
		if err != nil {
			return err
		}
		// Guests cannot read team-visible collections without a membership.
		rooms := []string{userRoom(ev.ActorID)}
		if c.GetString("permission") != "" {
			rooms = append(rooms, membersRoom(c.GetString("teamId")))
		}
		data, err := p.presentCollection(ctx, app, c)
		if err != nil {
			return err
		}
		if err := h.Emit(rooms, nil, ev.Name, data); err != nil {
			return err
		}
		err = h.Refresh(c.GetString("teamId"), "")
		return err

	case "collections.update":
		c, err := app.FindRecordById("collections", ev.CollectionID)
		if err != nil {
			return err
		}
		data, err := p.presentCollection(ctx, app, c)
		if err != nil {
			return err
		}
		if err := h.Emit(collectionChannels(ev, c), nil, ev.Name, data); err != nil {
			return err
		}
		if !hasChange(ev, "permission") {
			return nil
		}

		// Access follows the new permission.
		teamID := c.GetString("teamId")
		if err := h.Refresh(teamID, ""); err != nil {
			return err
		}
		if c.GetString("permission") != "" {
			return nil
		}

		// Everyone who could read the collection only because it was
		// team-visible must discard it: the team's members left out of its
		// room. They are found from the rooms as they are now, so an event
		// that refreshed the rooms first does not hide them. Guests never
		// had that access.
		left := h.outside(teamID, collectionRoom(c.Id), guestsRoom(teamID))
		return h.send(left, "collections.revoke_access", map[string]any{"modelId": c.Id})

	case "collections.delete":
		c, err := app.FindRecordById("collections", ev.CollectionID)
		if err != nil {
			return err
		}
		return h.Emit(collectionChannels(ev, c), nil, ev.Name, map[string]any{"modelId": ev.CollectionID})

	case "collections.archive", "collections.restore":
		c, err := app.FindRecordById("collections", ev.CollectionID)
		if err != nil || !c.GetDateTime("deletedAt").IsZero() {
			return err
		}
		archivedAt := changed(ev, ev.Name == "collections.archive", "archivedAt")
		return h.Emit(collectionChannels(ev, c), nil, ev.Name, map[string]any{
			"id": ev.CollectionID, "archivedAt": timeValue(archivedAt),
		})

	case "collections.move":
		return h.Emit([]string{collectionRoom(ev.CollectionID)}, nil, "collections.update_index", map[string]any{
			"collectionId": ev.CollectionID, "index": changed(ev, true, "index"),
		})

	case "collections.add_user":
		m, err := app.FindRecordById("user_permissions", ev.ModelID)
		if err != nil {
			return err
		}
		// The user is not in the collection's room yet.
		rooms := []string{userRoom(m.GetString("userId")), collectionRoom(m.GetString("outlineCollectionId"))}
		if err := h.Emit(rooms, nil, ev.Name, present.Membership(m)); err != nil {
			return err
		}
		err = h.Refresh(ev.TeamID, ev.UserID)
		return err

	case "collections.remove_user":
		// Everyone with access to the collection, the removed user included,
		// learns of the removal before the user's rooms are read again.
		if err := h.Emit([]string{collectionRoom(ev.CollectionID)}, nil, ev.Name, map[string]any{
			"userId": ev.UserID, "collectionId": ev.CollectionID, "id": ev.ModelID,
		}); err != nil {
			return err
		}
		err := h.Refresh(ev.TeamID, ev.UserID)
		return err

	case "collections.add_group":
		m, err := app.FindRecordById("group_permissions", dataString(ev, "membershipId"))
		if err != nil {
			return err
		}
		rooms := []string{groupRoom(m.GetString("groupId")), collectionRoom(m.GetString("outlineCollectionId"))}
		if err := h.Emit(rooms, nil, ev.Name, present.GroupMembership(m)); err != nil {
			return err
		}
		err = h.Refresh(ev.TeamID, "")
		return err

	case "collections.remove_group":
		if err := h.Emit([]string{collectionRoom(ev.CollectionID)}, nil, ev.Name, map[string]any{
			"groupId": ev.ModelID, "collectionId": ev.CollectionID, "id": dataString(ev, "membershipId"),
		}); err != nil {
			return err
		}
		err := h.Refresh(ev.TeamID, "")
		return err

	case "fileOperations.create", "fileOperations.update":
		op, err := app.FindRecordById("file_operations", ev.ModelID)
		if err != nil {
			return err
		}
		data, err := presentOne(app, op, present.FileOperations)
		if err != nil {
			return err
		}
		return h.Emit([]string{userRoom(ev.ActorID)}, nil, ev.Name, data)

	case "imports.create", "imports.update":
		imp, err := app.FindRecordById("imports", ev.ModelID)
		if err != nil {
			return err
		}
		return h.Emit([]string{userRoom(ev.ActorID)}, nil, ev.Name, presentImport(app, imp))

	case "pins.create", "pins.update":
		pin, err := app.FindRecordById("pins", ev.ModelID)
		if err != nil {
			return err
		}
		return h.Emit([]string{pinRoom(pin.GetString("outlineCollectionId"), pin.GetString("teamId"))}, nil, ev.Name, presentPin(pin))

	case "pins.delete":
		return h.Emit([]string{pinRoom(ev.CollectionID, ev.TeamID)}, nil, ev.Name, map[string]any{"modelId": ev.ModelID})

	case "shares.create", "shares.update", "shares.revoke":
		share, err := app.FindRecordById("shares", ev.ModelID)
		if err != nil {
			return err
		}
		rooms, err := shareRooms(app, share)
		if err != nil || len(rooms) == 0 {
			return err
		}
		except := []string{guestsRoom(share.GetString("teamId"))}
		if ev.Name == "shares.revoke" {
			return h.Emit(rooms, except, ev.Name, map[string]any{"modelId": ev.ModelID})
		}
		data, err := p.presentShare(app, share)
		if err != nil {
			return err
		}
		return h.Emit(rooms, except, ev.Name, data)

	case "comments.create", "comments.update", "comments.delete", "comments.add_reaction", "comments.remove_reaction":
		comment, err := app.FindRecordById("comments", ev.ModelID)
		if err != nil {
			return err
		}
		if ev.Name != "comments.delete" && !comment.GetDateTime("deletedAt").IsZero() {
			return nil
		}
		doc, err := activeDocument(app, comment.GetString("documentId"))
		if err != nil {
			return err
		}
		channels, err := documentChannels(app, ev, doc)
		if err != nil {
			return err
		}
		switch ev.Name {
		case "comments.delete":
			return h.Emit(channels, nil, ev.Name, map[string]any{"modelId": ev.ModelID})
		case "comments.add_reaction", "comments.remove_reaction":
			actor, err := app.FindRecordById("users", ev.ActorID)
			if err != nil {
				return err
			}
			return h.Emit(channels, nil, ev.Name, map[string]any{
				"emoji": ev.Data["emoji"], "commentId": ev.ModelID, "user": present.User(actor),
			})
		}
		data, err := presentOne(app, comment, present.Comments)
		if err != nil {
			return err
		}
		return h.Emit(channels, nil, ev.Name, data)

	case "notifications.create", "notifications.update":
		n, err := app.FindRecordById("notifications", ev.ModelID)
		if err != nil {
			return err
		}
		data, err := p.presentNotification(ctx, app, n)
		if err != nil {
			return err
		}
		return h.Emit([]string{userRoom(ev.UserID)}, nil, ev.Name, data)

	case "notifications.delete", "stars.delete", "subscriptions.delete":
		return h.Emit([]string{userRoom(ev.UserID)}, nil, ev.Name, map[string]any{"modelId": ev.ModelID})

	case "stars.create", "stars.update":
		star, err := app.FindRecordById("stars", ev.ModelID)
		if err != nil {
			return err
		}
		return h.Emit([]string{userRoom(ev.UserID)}, nil, ev.Name, presentStar(star))

	case "groups.create", "groups.update":
		g, err := app.FindRecordById("groups", ev.ModelID)
		if err != nil {
			return err
		}
		data, err := present.Groups(app, []*core.Record{g})
		if err != nil {
			return err
		}
		return h.Emit([]string{membersRoom(g.GetString("teamId"))}, nil, ev.Name, data[0])

	case "groups.add_user":
		gu := &core.Record{}
		err := app.RecordQuery("group_users").
			Where(dbx.HashExp{"groupId": ev.ModelID, "userId": ev.UserID}).Limit(1).One(gu)
		if err != nil {
			return err
		}
		if err := h.Emit([]string{membersRoom(ev.TeamID)}, nil, ev.Name, present.GroupUser(gu, findUser(app, gu.GetString("userId")), findUser(app, gu.GetString("createdById")))); err != nil {
			return err
		}
		// The user gains the group's collection and document memberships.
		memberships, err := groupMemberships(app, ev.ModelID)
		if err != nil {
			return err
		}
		for _, m := range memberships {
			if err := h.Emit([]string{userRoom(ev.UserID)}, nil, groupMembershipEvent(m, "add_group"), present.GroupMembership(m)); err != nil {
				return err
			}
		}
		err = h.Refresh(ev.TeamID, ev.UserID)
		return err

	case "groups.remove_user":
		if err := h.Emit([]string{membersRoom(ev.TeamID)}, nil, ev.Name, map[string]any{
			"event": ev.Name, "userId": ev.UserID, "groupId": ev.ModelID,
		}); err != nil {
			return err
		}
		memberships, err := groupMemberships(app, ev.ModelID)
		if err != nil {
			return err
		}
		for _, m := range memberships {
			if m.GetString("outlineCollectionId") == "" {
				continue
			}
			if err := h.Emit([]string{userRoom(ev.UserID)}, nil, "collections.remove_group", present.GroupMembership(m)); err != nil {
				return err
			}
		}
		err = h.Refresh(ev.TeamID, ev.UserID)
		return err

	case "groups.delete":
		if err := h.Emit([]string{membersRoom(ev.TeamID)}, nil, ev.Name, map[string]any{"modelId": ev.ModelID}); err != nil {
			return err
		}
		memberships, err := groupMemberships(app, ev.ModelID)
		if err != nil {
			return err
		}
		userIDs, err := collections.GroupUserIDs(app, ev.ModelID)
		if err != nil {
			return err
		}
		rooms := make([]string, len(userIDs))
		for i, id := range userIDs {
			rooms[i] = userRoom(id)
		}
		for _, m := range memberships {
			if err := h.Emit(rooms, nil, groupMembershipEvent(m, "remove_group"), present.GroupMembership(m)); err != nil {
				return err
			}
		}
		err = h.Refresh(ev.TeamID, "")
		return err

	case "subscriptions.create":
		s, err := app.FindRecordById("subscriptions", ev.ModelID)
		if err != nil {
			return err
		}
		return h.Emit([]string{userRoom(ev.UserID)}, nil, ev.Name, presentSubscription(s))

	case "teams.update":
		team, err := app.FindRecordById("teams", ev.TeamID)
		if err != nil {
			return err
		}
		data, err := p.presentTeam(app, team)
		if err != nil {
			return err
		}
		return h.Emit([]string{teamRoom(ev.TeamID)}, nil, ev.Name, data)

	case "users.update":
		user, err := app.FindRecordById("users", ev.UserID)
		if err != nil {
			return err
		}
		if err := h.Emit([]string{userRoom(user.Id)}, nil, ev.Name, present.UserWith(user, present.UserOptions{IncludeDetails: true, DefaultLanguage: p.Auth.DefaultLanguage})); err != nil {
			return err
		}
		return h.Emit([]string{teamRoom(user.GetString("teamId"))}, nil, ev.Name, present.User(user))

	case "users.promote", "users.demote":
		if err := h.Emit([]string{userRoom(ev.UserID)}, nil, ev.Name, map[string]any{"id": ev.UserID}); err != nil {
			return err
		}
		// The collections the user can access may have changed with the role.
		err := h.Refresh(ev.TeamID, ev.UserID)
		return err

	case "users.signout", "users.suspend":
		h.Disconnect(ev.UserID)
		return nil

	case "users.delete":
		if err := h.Emit([]string{teamRoom(ev.TeamID)}, nil, ev.Name, map[string]any{"modelId": ev.UserID}); err != nil {
			return err
		}
		h.Disconnect(ev.UserID)
		return nil

	case "userMemberships.update":
		data := map[string]any{}
		for k, v := range ev.Data {
			data[k] = v
		}
		data["id"] = ev.ModelID
		return h.Emit([]string{userRoom(ev.UserID)}, nil, ev.Name, data)
	}
	return nil
}

// descriptor is the {id, updatedAt} the web app compares with its copy to
// skip refetching what it already has.
func descriptor(r *core.Record) map[string]any {
	return map[string]any{"id": r.Id, "updatedAt": present.Time(r.GetDateTime("updatedAt"))}
}

// collectionChannels is getCollectionEventChannels: the actor, the
// collection, and the team's members unless the collection is private.
// Guests are never in the members room; they are in a collection's room
// when they have a membership.
func collectionChannels(ev events.Event, c *core.Record) []string {
	channels := append(actorRooms(ev), collectionRoom(c.Id))
	if c.GetString("permission") != "" {
		channels = append(channels, membersRoom(c.GetString("teamId")))
	}
	return channels
}

// actorRooms is the actor's room, when the event has an actor.
func actorRooms(ev events.Event) []string {
	if ev.ActorID == "" {
		return nil
	}
	return []string{userRoom(ev.ActorID)}
}

// collectionAudience is the channels of a collection, or only its room
// when it is gone.
func collectionAudience(app core.App, ev events.Event, id string) []string {
	if c := findCollection(app, id, false); c != nil {
		return collectionChannels(ev, c)
	}
	return []string{collectionRoom(id)}
}

// documentChannels is getDocumentEventChannels: the actor, the collection
// of a published document, and the users and groups with a membership on
// the document.
func documentChannels(app core.App, ev events.Event, doc *core.Record) ([]string, error) {
	channels := actorRooms(ev)
	if collectionID := doc.GetString("outlineCollectionId"); !doc.GetDateTime("publishedAt").IsZero() && collectionID != "" {
		channels = append(channels, collectionAudience(app, ev, collectionID)...)
	}
	members, err := documentMemberRooms(app, doc.Id)
	return append(channels, members...), err
}

// documentMemberRooms is the rooms of the users and groups with a
// membership on the document.
func documentMemberRooms(app core.App, documentID string) ([]string, error) {
	var userIDs, groupIDs []string
	err := app.DB().Select("userId").From("user_permissions").
		Where(dbx.HashExp{"documentId": documentID}).Column(&userIDs)
	if err != nil {
		return nil, err
	}
	err = app.DB().Select("groupId").From("group_permissions").
		Where(dbx.HashExp{"documentId": documentID, "deletedAt": ""}).Column(&groupIDs)
	if err != nil {
		return nil, err
	}
	rooms := make([]string, 0, len(userIDs)+len(groupIDs))
	for _, id := range userIDs {
		rooms = append(rooms, userRoom(id))
	}
	for _, id := range groupIDs {
		rooms = append(rooms, groupRoom(id))
	}
	return rooms, nil
}

// templateChannels is getTemplateEventChannels: the actor, and the
// template's collection or, for a workspace template, the team.
func templateChannels(app core.App, ev events.Event, t *core.Record) []string {
	if collectionID := t.GetString("outlineCollectionId"); collectionID != "" {
		return append(actorRooms(ev), collectionAudience(app, ev, collectionID)...)
	}
	return append(actorRooms(ev), teamRoom(t.GetString("teamId")))
}

// shareRooms is the audience of share events, as getShareEventOperator:
// those who can read the shared collection or document. Guests are left
// out by the caller.
func shareRooms(app core.App, share *core.Record) ([]string, error) {
	var rooms []string
	var doc *core.Record
	if id := share.GetString("documentId"); id != "" {
		doc, _ = app.FindRecordById("documents", id)
	}
	collectionID := share.GetString("outlineCollectionId")
	if collectionID == "" && doc != nil {
		collectionID = doc.GetString("outlineCollectionId")
	}
	switch {
	case collectionID != "":
		rooms = append(rooms, collectionRoom(collectionID))
	case doc != nil:
		rooms = append(rooms, userRoom(doc.GetString("createdById")))
	}
	if doc == nil {
		return rooms, nil
	}
	members, err := documentMemberRooms(app, doc.Id)
	return append(rooms, members...), err
}

// groupMembershipEvent names the event of a group membership change by
// whether the membership is on a collection or a document.
func groupMembershipEvent(m *core.Record, action string) string {
	if m.GetString("outlineCollectionId") != "" {
		return "collections." + action
	}
	return "documents." + action
}

func pinRoom(collectionID, teamID string) string {
	if collectionID != "" {
		return collectionRoom(collectionID)
	}
	return teamRoom(teamID)
}

// groupMemberships returns the group's collection and document memberships.
func groupMemberships(app core.App, groupID string) ([]*core.Record, error) {
	return app.FindAllRecords("group_permissions", dbx.HashExp{"groupId": groupID, "deletedAt": ""})
}

// findCollection returns a collection, or nil when it does not exist or is
// deleted and withDeleted is not set.
func findCollection(app core.App, id string, withDeleted bool) *core.Record {
	c, _ := records.FindByPk(app, "collections", id, withDeleted)
	return c
}

// activeDocument finds a document that is not deleted, as findByPk does
// without paranoid: false.
func activeDocument(app core.App, id string) (*core.Record, error) {
	doc, err := records.FindByPk(app, "documents", id, false)
	if err == nil && doc == nil {
		err = sql.ErrNoRows
	}
	return doc, err
}

// changed returns a field's new value (attributes) or previous one.
func changed(ev events.Event, attributes bool, field string) any {
	if ev.Changes == nil {
		return nil
	}
	if attributes {
		return ev.Changes.Attributes[field]
	}
	return ev.Changes.Previous[field]
}

func hasChange(ev events.Event, field string) bool {
	if ev.Changes == nil {
		return false
	}
	_, ok := ev.Changes.Attributes[field]
	return ok
}

// timeValue presents a date from a changeset, which holds PocketBase's
// format, as the API does.
func timeValue(v any) any {
	s, _ := v.(string)
	dt, err := types.ParseDateTime(s)
	if err != nil {
		return nil
	}
	return present.Time(dt)
}

func dataString(ev events.Event, key string) string {
	s, _ := ev.Data[key].(string)
	return s
}

func stringSlice(v any) []string {
	var out []string
	switch v := v.(type) {
	case []string:
		return v
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

// presentDocument is presentDocument(undefined, document): ProseMirror data
// and no viewer.
func (p *Processor) presentDocument(ctx context.Context, app core.App, doc *core.Record) (map[string]any, error) {
	d := &policy.Document{Record: doc}
	if c := findCollection(app, doc.GetString("outlineCollectionId"), false); c != nil {
		d.Collection = &policy.Collection{Record: c}
	}
	return p.presenter(app).Document(ctx, d, present.DocumentOptions{})
}

func (p *Processor) presentCollection(ctx context.Context, app core.App, c *core.Record) (map[string]any, error) {
	return p.presenter(app).Collection(ctx, c, present.CollectionOptions{})
}

func (p *Processor) presenter(app core.App) *present.Presenter {
	return &present.Presenter{App: app, Content: p.Content, APIVersion: 3}
}
