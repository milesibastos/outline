package realtime

import (
	"context"
	"path"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// The presenters below are the Node presenters the live updates need that
// the present package has no Go port of yet (stars and pins adapt the ported ones). Each matches the file named in
// its comment; move it to the present package when that model's API is
// ported, and call it from there.

// presentStar is present.Star for a stars record.
func presentStar(s *core.Record) map[string]any {
	return present.Star(&repo.Star{
		ID: s.Id, UserID: s.GetString("userId"), DocumentID: s.GetString("documentId"),
		CollectionID: s.GetString("outlineCollectionId"), Index: s.GetString("index"),
		CreatedAt: s.GetDateTime("createdAt").Time(), UpdatedAt: s.GetDateTime("updatedAt").Time(),
	})
}

// presentPin is present.Pin for a pins record.
func presentPin(p *core.Record) map[string]any {
	return present.Pin(&repo.Pin{
		ID: p.Id, DocumentID: p.GetString("documentId"), CollectionID: p.GetString("outlineCollectionId"),
		TeamID: p.GetString("teamId"), CreatedByID: p.GetString("createdById"), Index: p.GetString("index"),
		CreatedAt: p.GetDateTime("createdAt").Time(), UpdatedAt: p.GetDateTime("updatedAt").Time(),
	})
}

// presentSubscription is server/presenters/subscription.ts.
func presentSubscription(s *core.Record) map[string]any {
	return map[string]any{
		"id":           s.Id,
		"userId":       s.GetString("userId"),
		"documentId":   present.Nullable(s.GetString("documentId")),
		"collectionId": present.Nullable(s.GetString("outlineCollectionId")),
		"event":        s.GetString("event"),
		"createdAt":    present.Time(s.GetDateTime("createdAt")),
		"updatedAt":    present.Time(s.GetDateTime("updatedAt")),
	}
}

// presentUserDetails is presentUser with includeDetails, for the user
// themselves.
func presentUserDetails(u *core.Record) map[string]any {
	out := present.User(u)
	out["email"] = present.Nullable(u.GetString("email"))
	out["language"] = present.Nullable(u.GetString("language"))
	out["preferences"] = present.JSON(u, "preferences")
	out["notificationSettings"] = present.JSON(u, "notificationSettings")
	return out
}

// findUser returns a user by id, or nil.
func findUser(app core.App, id string) *core.Record {
	if id == "" {
		return nil
	}
	u, _ := app.FindRecordById("users", id)
	return u
}

// presentGroupUser is server/presenters/groupUser.ts, with createdBy.
func presentGroupUser(app core.App, gu *core.Record) map[string]any {
	out := map[string]any{
		"id":          gu.GetString("userId") + "-" + gu.GetString("groupId"),
		"userId":      gu.GetString("userId"),
		"groupId":     gu.GetString("groupId"),
		"permission":  gu.GetString("permission"),
		"createdById": gu.GetString("createdById"),
		"createdAt":   present.Time(gu.GetDateTime("createdAt")),
	}
	if by := findUser(app, gu.GetString("createdById")); by != nil {
		out["createdBy"] = present.User(by)
	}
	return out
}

// presentComment is server/presenters/comment.ts, without anchor text.
func presentComment(app core.App, c *core.Record) map[string]any {
	reactions := present.JSON(c, "reactions")
	if reactions == nil {
		reactions = []any{}
	}
	return map[string]any{
		"id":              c.Id,
		"data":            present.JSON(c, "data"),
		"documentId":      c.GetString("documentId"),
		"parentCommentId": present.Nullable(c.GetString("parentCommentId")),
		"createdBy":       present.User(findUser(app, c.GetString("createdById"))),
		"createdById":     c.GetString("createdById"),
		"resolvedAt":      present.Time(c.GetDateTime("resolvedAt")),
		"resolvedBy":      present.User(findUser(app, c.GetString("resolvedById"))),
		"resolvedById":    present.Nullable(c.GetString("resolvedById")),
		"createdAt":       present.Time(c.GetDateTime("createdAt")),
		"updatedAt":       present.Time(c.GetDateTime("updatedAt")),
		"reactions":       reactions,
	}
}

// presentFileOperation is server/presenters/fileOperation.ts.
func presentFileOperation(app core.App, op *core.Record) map[string]any {
	name := path.Base(op.GetString("key"))
	if op.GetString("key") == "" {
		name = ""
	}
	if c := findCollection(app, op.GetString("outlineCollectionId"), true); c != nil && c.GetString("name") != "" {
		name = c.GetString("name")
	} else if id := op.GetString("documentId"); id != "" {
		if d, err := app.FindRecordById("documents", id); err == nil && d.GetString("title") != "" {
			name = d.GetString("title")
		}
	}
	return map[string]any{
		"id":           op.Id,
		"type":         op.GetString("type"),
		"format":       op.GetString("format"),
		"name":         name,
		"state":        op.GetString("state"),
		"error":        present.Nullable(op.GetString("error")),
		"size":         op.GetInt("size"),
		"collectionId": present.Nullable(op.GetString("outlineCollectionId")),
		"documentId":   present.Nullable(op.GetString("documentId")),
		"user":         present.User(findUser(app, op.GetString("userId"))),
		"createdAt":    present.Time(op.GetDateTime("createdAt")),
		"updatedAt":    present.Time(op.GetDateTime("updatedAt")),
	}
}

// presentImport is server/presenters/import.ts.
func presentImport(app core.App, imp *core.Record) map[string]any {
	return map[string]any{
		"id":            imp.Id,
		"name":          imp.GetString("name"),
		"service":       imp.GetString("service"),
		"state":         imp.GetString("state"),
		"documentCount": imp.GetInt("documentCount"),
		"collectionId":  present.Nullable(imp.GetString("outlineCollectionId")),
		"documentId":    present.Nullable(imp.GetString("documentId")),
		"error":         present.Nullable(imp.GetString("error")),
		"createdBy":     present.User(findUser(app, imp.GetString("createdById"))),
		"createdById":   imp.GetString("createdById"),
		"createdAt":     present.Time(imp.GetDateTime("createdAt")),
		"updatedAt":     present.Time(imp.GetDateTime("updatedAt")),
	}
}

// presentTeam is server/presenters/team.ts, without the billing plan.
func (p *Processor) presentTeam(app core.App, team *core.Record) (map[string]any, error) {
	domains, err := auth.AllowedDomains(app, team.Id)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"id":                     team.Id,
		"name":                   team.GetString("name"),
		"description":            present.Nullable(team.GetString("description")),
		"avatarUrl":              present.Nullable(team.GetString("avatarUrl")),
		"sharing":                team.GetBool("sharing"),
		"memberCollectionCreate": team.GetBool("memberCollectionCreate"),
		"memberTeamCreate":       team.GetBool("memberTeamCreate"),
		"defaultCollectionId":    present.Nullable(team.GetString("defaultCollectionId")),
		"documentEmbeds":         team.GetBool("documentEmbeds"),
		"guestSignin":            team.GetBool("guestSignin"),
		"passkeysEnabled":        team.GetBool("passkeysEnabled"),
		"subdomain":              present.Nullable(team.GetString("subdomain")),
		"domain":                 present.Nullable(team.GetString("domain")),
		"url":                    auth.TeamURL(p.Auth, team),
		"defaultUserRole":        team.GetString("defaultUserRole"),
		"inviteRequired":         team.GetBool("inviteRequired"),
		"allowedDomains":         domains,
		"preferences":            present.JSON(team, "preferences"),
		"guidanceMCP":            present.Nullable(team.GetString("guidanceMCP")),
	}, nil
}

// presentShare is server/presenters/share.ts for a team member who is not
// an admin, so without lastAccessedAt.
func (p *Processor) presentShare(app core.App, share *core.Record) (map[string]any, error) {
	out := map[string]any{
		"id":                    share.Id,
		"collectionId":          present.Nullable(share.GetString("outlineCollectionId")),
		"documentId":            present.Nullable(share.GetString("documentId")),
		"published":             share.GetBool("published"),
		"urlId":                 present.Nullable(share.GetString("urlId")),
		"includeChildDocuments": share.GetBool("includeChildDocuments"),
		"allowIndexing":         share.GetBool("allowIndexing"),
		"allowSubscriptions":    share.GetBool("allowSubscriptions"),
		"showLastUpdated":       share.GetBool("showLastUpdated"),
		"showTOC":               share.GetBool("showTOC"),
		"title":                 present.Nullable(share.GetString("title")),
		"iconUrl":               present.Nullable(share.GetString("iconUrl")),
		"expiresAt":             present.Time(share.GetDateTime("expiresAt")),
		"views":                 share.GetInt("views"),
		"domain":                present.Nullable(share.GetString("domain")),
		"createdAt":             present.Time(share.GetDateTime("createdAt")),
		"updatedAt":             present.Time(share.GetDateTime("updatedAt")),
	}
	if c := findCollection(app, share.GetString("outlineCollectionId"), true); c != nil {
		out["sourceTitle"] = c.GetString("name")
		out["sourcePath"] = urls.CollectionPath(c.GetString("name"), c.GetString("urlId"))
	}
	if id := share.GetString("documentId"); id != "" {
		if d, err := app.FindRecordById("documents", id); err == nil {
			docPath := urls.DocumentPath(d.GetString("title"), d.GetString("urlId"))
			out["documentTitle"] = d.GetString("title")
			out["documentUrl"] = docPath
			if out["sourceTitle"] == nil {
				out["sourceTitle"] = d.GetString("title")
				out["sourcePath"] = docPath
			}
		}
	}
	if u := findUser(app, share.GetString("userId")); u != nil {
		out["createdBy"] = present.User(u)
	}

	// Share.canonicalUrl.
	team, err := app.FindRecordById("teams", share.GetString("teamId"))
	if err != nil {
		return nil, err
	}
	switch {
	case share.GetString("domain") != "":
		out["url"] = auth.DomainURL(p.Auth, share.GetString("domain"))
	case share.GetString("urlId") != "":
		out["url"] = auth.TeamURL(p.Auth, team) + "/s/" + share.GetString("urlId")
	default:
		out["url"] = auth.TeamURL(p.Auth, team) + "/s/" + share.Id
	}
	return out, nil
}

// presentNotification is server/presenters/notification.ts, with the
// associations the Notification model loads by default.
func (p *Processor) presentNotification(ctx context.Context, app core.App, n *core.Record) (map[string]any, error) {
	out := map[string]any{
		"id":              n.Id,
		"viewedAt":        present.Time(n.GetDateTime("viewedAt")),
		"accessRequestId": present.Nullable(n.GetString("accessRequestId")),
		"archivedAt":      present.Time(n.GetDateTime("archivedAt")),
		"createdAt":       present.Time(n.GetDateTime("createdAt")),
		"event":           n.GetString("event"),
		"userId":          n.GetString("userId"),
		"actorId":         present.Nullable(n.GetString("actorId")),
		"commentId":       present.Nullable(n.GetString("commentId")),
		"documentId":      present.Nullable(n.GetString("documentId")),
		"revisionId":      present.Nullable(n.GetString("revisionId")),
		"collectionId":    present.Nullable(n.GetString("outlineCollectionId")),
		"groupId":         present.Nullable(n.GetString("groupId")),
		"fileOperationId": present.Nullable(n.GetString("fileOperationId")),
		"data":            present.JSON(n, "data"),
	}
	if id := n.GetString("accessRequestId"); id != "" {
		if r, err := app.FindRecordById("access_requests", id); err == nil {
			out["accessRequestStatus"] = r.GetString("status")
		}
	}
	if u := findUser(app, n.GetString("actorId")); u != nil {
		out["actor"] = present.User(u)
	}
	if id := n.GetString("commentId"); id != "" {
		if c, err := app.FindRecordById("comments", id); err == nil {
			out["comment"] = presentComment(app, c)
		}
	}
	if id := n.GetString("documentId"); id != "" {
		if d, err := activeDocument(app, id); err == nil {
			if out["document"], err = p.presentDocument(ctx, app, d); err != nil {
				return nil, err
			}
		}
	}
	if id := n.GetString("groupId"); id != "" {
		if g, err := app.FindRecordById("groups", id); err == nil {
			groups, err := present.Groups(app, []*core.Record{g})
			if err != nil {
				return nil, err
			}
			out["group"] = groups[0]
		}
	}
	if id := n.GetString("fileOperationId"); id != "" {
		if op, err := app.FindRecordById("file_operations", id); err == nil {
			out["fileOperation"] = presentFileOperation(app, op)
		}
	}
	return out, nil
}
