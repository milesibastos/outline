package present

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// ShareModels are a share and the associations presentShare reads, nil
// when not loaded or missing.
type ShareModels struct {
	Share      *core.Record
	Collection *core.Record
	Document   *core.Record

	// User created the share; deleted users are still presented.
	User *core.Record

	// URL is Share.canonicalUrl (auth.ShareURL).
	URL string
}

// ShareOptions are presentShare's options.
type ShareOptions struct {
	// IsAdmin is whether the viewer is an admin of the team that owns the
	// share, who also sees lastAccessedAt.
	IsAdmin bool

	// IsPublic is whether the share is presented to a viewer without access
	// to it, who does not see who created it.
	IsPublic bool
}

// Share is presentShare (server/presenters/share.ts).
func Share(m ShareModels, opts ShareOptions) map[string]any {
	s := m.Share
	out := map[string]any{
		"id":                    s.Id,
		"collectionId":          Nullable(s.GetString("outlineCollectionId")),
		"documentId":            Nullable(s.GetString("documentId")),
		"published":             s.GetBool("published"),
		"url":                   m.URL,
		"urlId":                 Nullable(s.GetString("urlId")),
		"includeChildDocuments": s.GetBool("includeChildDocuments"),
		"allowIndexing":         s.GetBool("allowIndexing"),
		"allowSubscriptions":    s.GetBool("allowSubscriptions"),
		"showLastUpdated":       s.GetBool("showLastUpdated"),
		"showTOC":               s.GetBool("showTOC"),
		"title":                 Nullable(s.GetString("title")),
		"iconUrl":               Nullable(s.GetString("iconUrl")),
		"expiresAt":             Time(s.GetDateTime("expiresAt")),
		"views":                 s.GetInt("views"),
		"domain":                Nullable(s.GetString("domain")),
		"createdAt":             Time(s.GetDateTime("createdAt")),
		"updatedAt":             Time(s.GetDateTime("updatedAt")),
	}
	if d := m.Document; d != nil {
		out["documentTitle"] = d.GetString("title")
		out["documentUrl"] = documentPath(d)
		out["sourceTitle"] = d.GetString("title")
		out["sourcePath"] = documentPath(d)
	}
	if c := m.Collection; c != nil {
		out["sourceTitle"] = c.GetString("name")
		out["sourcePath"] = collectionPath(c)
	}
	if m.User != nil && !opts.IsPublic {
		out["createdBy"] = User(m.User)
	}

	// lastAccessedAt || undefined: never accessed is left out too.
	if at := s.GetDateTime("lastAccessedAt"); opts.IsAdmin && !at.IsZero() {
		out["lastAccessedAt"] = Time(at)
	}
	return out
}
