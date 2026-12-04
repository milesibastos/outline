package notifications

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/accessrequests"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// This file ports DocumentAccessRequestNotificationsTask.

// documentAccessRequest notifies the users who can manage the document of a
// pending access request.
func (t *tasks) documentAccessRequest(ctx context.Context, app core.App, ev events.Event) error {
	d, err := documents.Find(app, ev.DocumentID, false)
	if err != nil || d == nil {
		return err
	}
	req, err := app.FindRecordById("access_requests", ev.ModelID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || req.GetString("status") != accessrequests.StatusPending {
		return err
	}
	recipients, err := documentAdmins(app, d)
	if err != nil {
		return err
	}
	var ns []notification
	for _, u := range recipients {
		if u.Id == ev.ActorID || !subscribedTo(u, "access_requests.create") {
			continue
		}
		ns = append(ns, notification{
			Event: "access_requests.create", UserID: u.Id, ActorID: ev.ActorID, TeamID: ev.TeamID,
			DocumentID: d.Id, AccessRequestID: req.Id,
		})
	}
	return createNotifications(ctx, app, t.pub, ns...)
}

// documentAdmins is findDocumentAdmins: the users who can manage the
// document, from the first of these that has any: its owners and its
// collection's, its admin members, its collection's owner or admin members,
// and the workspace admins.
func documentAdmins(app core.App, d *core.Record) ([]*core.Record, error) {
	var c *core.Record
	if id := d.GetString("outlineCollectionId"); id != "" {
		var err error
		if c, err = collections.Find(app, id, true); err != nil {
			return nil, err
		}
	}
	owners, err := documentOwners(app, d, c)
	if err != nil || len(owners) > 0 {
		return owners, err
	}
	ids, err := policy.MemberUserIDs(app, "documentId", d.Id, policy.PermissionAdmin)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 && c != nil && c.GetDateTime("deletedAt").IsZero() {
		if owner := c.GetString("ownerId"); owner != "" {
			// Only the owner manages a personal collection, never the
			// workspace admins.
			ids = []string{owner}
		} else if ids, err = policy.MemberUserIDs(app, "outlineCollectionId", c.Id, policy.PermissionAdmin); err != nil {
			return nil, err
		}
	}
	if len(ids) > 0 {
		return teamUsers(app, d.GetString("teamId"), dbx.HashExp{"id": list.ToInterfaceSlice(ids)})
	}
	return teamUsers(app, d.GetString("teamId"), dbx.HashExp{"role": policy.RoleAdmin})
}

// documentOwners is findDocumentOwners: the owners of the document and of
// its collection c, which may be deleted or nil, who may manage its users.
func documentOwners(app core.App, d, c *core.Record) ([]*core.Record, error) {
	ids := d.GetStringSlice("ownerIds")
	if c != nil {
		ids = slices.Concat(c.GetStringSlice("ownerIds"), ids)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	users, err := teamUsers(app, d.GetString("teamId"), dbx.HashExp{"id": list.ToInterfaceSlice(ids)})
	if err != nil || len(users) == 0 {
		return nil, err
	}
	team, err := app.FindRecordById("teams", d.GetString("teamId"))
	if err != nil {
		return nil, err
	}
	var out []*core.Record
	for _, u := range users {
		ok, err := policy.CanDocumentRecord(app, policy.NewActor(u, team), d, "manageUsers")
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, u)
		}
	}
	return out, nil
}

// teamUsers returns the users of the workspace that match where and are not
// deleted or suspended.
func teamUsers(app core.App, teamID string, where dbx.Expression) ([]*core.Record, error) {
	return app.FindAllRecords("users", dbx.HashExp{"teamId": teamID, "deletedAt": "", "suspendedAt": ""}, where)
}
