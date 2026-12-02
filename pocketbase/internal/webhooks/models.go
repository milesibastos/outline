package webhooks

import (
	"context"
	"path"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// The presenters below are the Node presenters webhook payloads need that
// the present package has no Go port of yet. Each names the file it
// matches; move it to the present package when that model's API is ported
// (stars and pins #34, comments #41, groups #36, revisions W10, shares
// F3.3, views W14, teams W5), and call it from there.

// presentStar is server/presenters/star.ts, and pin.ts, which has the same
// shape.
func presentStar(s *core.Record) map[string]any {
	return map[string]any{
		"id":           s.Id,
		"documentId":   present.Nullable(s.GetString("documentId")),
		"collectionId": present.Nullable(s.GetString("outlineCollectionId")),
		"index":        present.Nullable(s.GetString("index")),
		"createdAt":    present.Time(s.GetDateTime("createdAt")),
		"updatedAt":    present.Time(s.GetDateTime("updatedAt")),
	}
}

// presentView is server/presenters/view.ts.
func presentView(v, user *core.Record) map[string]any {
	return map[string]any{
		"id":            v.Id,
		"documentId":    v.GetString("documentId"),
		"count":         v.GetInt("count"),
		"firstViewedAt": present.Time(v.GetDateTime("createdAt")),
		"lastViewedAt":  present.Time(v.GetDateTime("updatedAt")),
		"userId":        v.GetString("userId"),
		"user":          presentUser(user),
	}
}

// presentComment is server/presenters/comment.ts, without anchor text.
func presentComment(c *core.Record, users map[string]*core.Record) map[string]any {
	resolvedBy := any(nil)
	if u := users[c.GetString("resolvedById")]; u != nil {
		resolvedBy = present.User(u)
	}
	reactions := present.JSON(c, "reactions")
	if reactions == nil {
		reactions = []any{}
	}
	return map[string]any{
		"id":              c.Id,
		"data":            present.JSON(c, "data"),
		"documentId":      c.GetString("documentId"),
		"parentCommentId": present.Nullable(c.GetString("parentCommentId")),
		"createdBy":       presentUser(users[c.GetString("createdById")]),
		"createdById":     c.GetString("createdById"),
		"resolvedAt":      present.Time(c.GetDateTime("resolvedAt")),
		"resolvedBy":      resolvedBy,
		"resolvedById":    present.Nullable(c.GetString("resolvedById")),
		"createdAt":       present.Time(c.GetDateTime("createdAt")),
		"updatedAt":       present.Time(c.GetDateTime("updatedAt")),
		"reactions":       reactions,
	}
}

// presentGroupUser is server/presenters/groupUser.ts, without the user.
func presentGroupUser(gu *core.Record) map[string]any {
	return map[string]any{
		"id":          gu.GetString("userId") + "-" + gu.GetString("groupId"),
		"userId":      gu.GetString("userId"),
		"groupId":     gu.GetString("groupId"),
		"permission":  gu.GetString("permission"),
		"createdById": present.Nullable(gu.GetString("createdById")),
		"createdAt":   present.Time(gu.GetDateTime("createdAt")),
	}
}

// presentFileOperation is server/presenters/fileOperation.ts.
func presentFileOperation(app core.App, f *core.Record) map[string]any {
	name := path.Base(f.GetString("key"))
	if f.GetString("key") == "" {
		name = ""
	}
	if c, _ := app.FindRecordById("collections", f.GetString("outlineCollectionId")); c != nil && c.GetString("name") != "" {
		name = c.GetString("name")
	} else if d, _ := app.FindRecordById("documents", f.GetString("documentId")); d != nil {
		name = displayTitle(d)
	}
	user, _ := app.FindRecordById("users", f.GetString("userId"))
	return map[string]any{
		"id":           f.Id,
		"type":         f.GetString("type"),
		"format":       f.GetString("format"),
		"name":         name,
		"state":        f.GetString("state"),
		"error":        present.Nullable(f.GetString("error")),
		"size":         f.GetInt("size"),
		"collectionId": present.Nullable(f.GetString("outlineCollectionId")),
		"documentId":   present.Nullable(f.GetString("documentId")),
		"user":         presentUser(user),
		"createdAt":    present.Time(f.GetDateTime("createdAt")),
		"updatedAt":    present.Time(f.GetDateTime("updatedAt")),
	}
}

// presentShare is server/presenters/share.ts for an admin of the team,
// which is how webhook payloads present it.
func presentShare(app core.App, teamURL string, s *core.Record) map[string]any {
	var sourceTitle, sourcePath, documentTitle, documentURL any
	if c, _ := app.FindRecordById("collections", s.GetString("outlineCollectionId")); c != nil {
		sourceTitle, sourcePath = c.GetString("name"), urls.CollectionPath(c.GetString("name"), c.GetString("urlId"))
	}
	if d, _ := app.FindRecordById("documents", s.GetString("documentId")); d != nil {
		documentTitle, documentURL = d.GetString("title"), urls.DocumentPath(d.GetString("title"), d.GetString("urlId"))
		if sourceTitle == nil {
			sourceTitle, sourcePath = documentTitle, documentURL
		}
	}
	url := teamURL + "/s/" + s.Id
	if s.GetString("urlId") != "" {
		url = teamURL + "/s/" + s.GetString("urlId")
	}
	out := map[string]any{
		"id":                    s.Id,
		"sourceTitle":           sourceTitle,
		"sourcePath":            sourcePath,
		"collectionId":          present.Nullable(s.GetString("outlineCollectionId")),
		"documentId":            present.Nullable(s.GetString("documentId")),
		"documentTitle":         documentTitle,
		"documentUrl":           documentURL,
		"published":             s.GetBool("published"),
		"url":                   url,
		"urlId":                 present.Nullable(s.GetString("urlId")),
		"includeChildDocuments": s.GetBool("includeChildDocuments"),
		"allowIndexing":         s.GetBool("allowIndexing"),
		"allowSubscriptions":    s.GetBool("allowSubscriptions"),
		"showLastUpdated":       s.GetBool("showLastUpdated"),
		"showTOC":               s.GetBool("showTOC"),
		"title":                 present.Nullable(s.GetString("title")),
		"iconUrl":               present.Nullable(s.GetString("iconUrl")),
		"expiresAt":             present.Time(s.GetDateTime("expiresAt")),
		"views":                 s.GetInt("views"),
		"domain":                present.Nullable(s.GetString("domain")),
		"createdAt":             present.Time(s.GetDateTime("createdAt")),
		"updatedAt":             present.Time(s.GetDateTime("updatedAt")),
	}
	if t := s.GetDateTime("lastAccessedAt"); !t.IsZero() {
		out["lastAccessedAt"] = present.Time(t)
	}
	if u, _ := app.FindRecordById("users", s.GetString("userId")); u != nil {
		out["createdBy"] = present.User(u)
	}
	return out
}

// teamPreferences are TeamPreference's values: presentTeam drops other keys.
var teamPreferences = []string{
	"seamlessEdit", "publicBranding", "viewersCanExport", "membersCanInvite",
	"membersCanCreateApiKey", "membersCanDeleteAccount", "previewsInEmails", "commenting",
	"customTheme", "tocPosition", "preventDocumentEmbedding", "emailDisplay", "mcp",
	"disabledEmbeds", "personalDocs", "defaultShareExpiryDays",
}

// presentTeam is server/presenters/team.ts, on the Community plan.
func presentTeam(app core.App, teamURL string, t *core.Record) map[string]any {
	domains := []string{}
	var rows []*core.Record
	if err := app.RecordQuery("team_domains").AndWhere(dbx.HashExp{"teamId": t.Id}).All(&rows); err == nil {
		for _, d := range rows {
			domains = append(domains, d.GetString("name"))
		}
	}
	var prefs map[string]any
	preferences := any(nil)
	if _ = t.UnmarshalJSONField("preferences", &prefs); prefs != nil {
		picked := map[string]any{}
		for _, k := range teamPreferences {
			if v, ok := prefs[k]; ok {
				picked[k] = v
			}
		}
		preferences = picked
	}
	return map[string]any{
		"id":                     t.Id,
		"name":                   t.GetString("name"),
		"description":            present.Nullable(t.GetString("description")),
		"avatarUrl":              present.Nullable(t.GetString("avatarUrl")),
		"sharing":                t.GetBool("sharing"),
		"memberCollectionCreate": t.GetBool("memberCollectionCreate"),
		"memberTeamCreate":       t.GetBool("memberTeamCreate"),
		"defaultCollectionId":    present.Nullable(t.GetString("defaultCollectionId")),
		"documentEmbeds":         t.GetBool("documentEmbeds"),
		"guestSignin":            t.GetBool("guestSignin"),
		"passkeysEnabled":        t.GetBool("passkeysEnabled"),
		"subdomain":              present.Nullable(t.GetString("subdomain")),
		"domain":                 present.Nullable(t.GetString("domain")),
		"url":                    teamURL,
		"defaultUserRole":        t.GetString("defaultUserRole"),
		"inviteRequired":         t.GetBool("inviteRequired"),
		"allowedDomains":         domains,
		"preferences":            preferences,
		"guidanceMCP":            present.Nullable(t.GetString("guidanceMCP")),
		"plan":                   "community",
		"entitlements":           []string{"documentOwners"},
	}
}

// presentRevision is server/presenters/revision.ts: the content is the
// stored ProseMirror JSON, or the markdown of older revisions parsed, and
// the text is its markdown.
func presentRevision(ctx context.Context, app core.App, conv content.Converter, r *core.Record) (map[string]any, error) {
	data := content.Data(nil)
	if raw := present.JSON(r, "content"); raw != nil {
		data = content.Data(r.GetString("content"))
	} else {
		var err error
		if data, err = conv.MarkdownToProsemirror(ctx, r.GetString("text")); err != nil {
			return nil, err
		}
	}
	text, err := conv.ProsemirrorToMarkdown(ctx, data, "")
	if err != nil {
		return nil, err
	}
	users, err := present.ByID(app, "users", append(r.GetStringSlice("collaboratorIds"), r.GetString("userId")))
	if err != nil {
		return nil, err
	}
	collaborators := []any{}
	for _, id := range r.GetStringSlice("collaboratorIds") {
		if u := users[id]; u != nil {
			collaborators = append(collaborators, present.User(u))
		}
	}
	out := map[string]any{
		"id":            r.Id,
		"documentId":    r.GetString("documentId"),
		"title":         r.GetString("title"),
		"name":          present.Nullable(r.GetString("name")),
		"data":          data,
		"text":          text,
		"icon":          present.Nullable(r.GetString("icon")),
		"color":         present.Nullable(r.GetString("color")),
		"collaborators": collaborators,
		"createdAt":     present.Time(r.GetDateTime("createdAt")),
		"createdBy":     presentUser(users[r.GetString("userId")]),
		"createdById":   r.GetString("userId"),
		"deletedAt":     present.Time(r.GetDateTime("deletedAt")),
	}
	var meta map[string]any
	if _ = r.UnmarshalJSONField("sourceMetadata", &meta); meta != nil {
		out["sourceMetadata"] = map[string]any{"authType": meta["authType"]}
	}
	return out, nil
}

// presentUser is presentUser, or null for a user that no longer exists.
func presentUser(u *core.Record) any {
	if u == nil {
		return nil
	}
	return present.User(u)
}

// displayTitle is Document.displayTitle.
func displayTitle(d *core.Record) string {
	if t := d.GetString("title"); t != "" {
		return t
	}
	return "Untitled"
}
