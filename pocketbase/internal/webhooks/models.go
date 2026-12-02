package webhooks

import (
	"cmp"
	"context"
	"net/url"
	"path"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// The presenters below are the Node presenters webhook payloads need that
// the present package has no Go port of yet. Each names the file it
// matches; move it to the present package when that model's API is ported
// (comments #41, revisions W10, shares F3.3, views W14, teams W5), and
// call it from there.

// presentView is server/presenters/view.ts.
func presentView(v, user *core.Record) map[string]any {
	return map[string]any{
		"id":            v.Id,
		"documentId":    v.GetString("documentId"),
		"count":         v.GetInt("count"),
		"firstViewedAt": present.Time(v.GetDateTime("createdAt")),
		"lastViewedAt":  present.Time(v.GetDateTime("updatedAt")),
		"userId":        v.GetString("userId"),
		"user":          present.User(user),
	}
}

// presentComment is server/presenters/comment.ts, without anchor text.
func presentComment(c *core.Record, users map[string]*core.Record) map[string]any {
	reactions := present.JSON(c, "reactions")
	if reactions == nil {
		reactions = []any{}
	}
	return map[string]any{
		"id":              c.Id,
		"data":            present.JSON(c, "data"),
		"documentId":      c.GetString("documentId"),
		"parentCommentId": present.Nullable(c.GetString("parentCommentId")),
		"createdBy":       present.User(users[c.GetString("createdById")]),
		"createdById":     c.GetString("createdById"),
		"resolvedAt":      present.Time(c.GetDateTime("resolvedAt")),
		"resolvedBy":      present.User(users[c.GetString("resolvedById")]),
		"resolvedById":    present.Nullable(c.GetString("resolvedById")),
		"createdAt":       present.Time(c.GetDateTime("createdAt")),
		"updatedAt":       present.Time(c.GetDateTime("updatedAt")),
		"reactions":       reactions,
	}
}

// presentGroupUser is presentGroupUser without includeUser, as webhook
// payloads present it.
func presentGroupUser(gu *core.Record) map[string]any {
	out := present.GroupUser(gu, nil, nil)
	delete(out, "user")
	return out
}

// presentFileOperation is server/presenters/fileOperation.ts, with the
// name taken from the collection, document or file.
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
	return present.FileOperation(f, name, user)
}

// presentShare is server/presenters/share.ts without options, as webhook
// payloads present it: not for an admin, so without lastAccessedAt.
// baseURL is the server's URL, whose protocol and port a share on a custom
// domain keeps.
func presentShare(app core.App, teamURL, baseURL string, s *core.Record) map[string]any {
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
	out := map[string]any{
		"id":                    s.Id,
		"sourceTitle":           sourceTitle,
		"sourcePath":            sourcePath,
		"collectionId":          present.Nullable(s.GetString("outlineCollectionId")),
		"documentId":            present.Nullable(s.GetString("documentId")),
		"documentTitle":         documentTitle,
		"documentUrl":           documentURL,
		"published":             s.GetBool("published"),
		"url":                   shareURL(teamURL, baseURL, s),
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
	if u, _ := app.FindRecordById("users", s.GetString("userId")); u != nil {
		out["createdBy"] = present.User(u)
	}
	return out
}

// shareURL is Share.canonicalUrl: the custom domain, with the server's
// protocol and port, or the share's path on the team's url.
func shareURL(teamURL, baseURL string, s *core.Record) string {
	if domain := s.GetString("domain"); domain != "" {
		base, err := url.Parse(baseURL)
		if err != nil || base.Scheme == "" {
			return "https://" + domain
		}

		// URL.port is empty for the scheme's default port.
		port := base.Port()
		if (base.Scheme == "https" && port == "443") || (base.Scheme == "http" && port == "80") {
			port = ""
		}
		if port != "" {
			return base.Scheme + "://" + domain + ":" + port
		}
		return base.Scheme + "://" + domain
	}
	return teamURL + "/s/" + cmp.Or(s.GetString("urlId"), s.Id)
}

// teamPreferences are TeamPreference's values: presentTeam drops other keys.
var teamPreferences = []string{
	"seamlessEdit", "publicBranding", "viewersCanExport", "membersCanInvite",
	"membersCanCreateApiKey", "membersCanDeleteAccount", "previewsInEmails", "commenting",
	"customTheme", "tocPosition", "preventDocumentEmbedding", "emailDisplay", "mcp",
	"disabledEmbeds", "personalDocs", "defaultShareExpiryDays",
}

// presentTeam is server/presenters/team.ts, on the Community plan.
// guestSignin is Team.emailSigninEnabled, which needs email to be set up.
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
		"guestSignin":            t.GetBool("guestSignin") && mail.Enabled(app),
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
	text, err := conv.ProsemirrorToMarkdown(ctx, data, content.MarkdownOptions{})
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
		"createdBy":     present.User(users[r.GetString("userId")]),
		"createdById":   r.GetString("userId"),
		"deletedAt":     present.Time(r.GetDateTime("deletedAt")),
	}
	var meta map[string]any
	if _ = r.UnmarshalJSONField("sourceMetadata", &meta); meta != nil {
		out["sourceMetadata"] = map[string]any{"authType": meta["authType"]}
	}
	return out, nil
}

// displayTitle is Document.displayTitle.
func displayTitle(d *core.Record) string {
	if t := d.GetString("title"); t != "" {
		return t
	}
	return "Untitled"
}
