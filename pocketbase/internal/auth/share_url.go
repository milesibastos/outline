package auth

import (
	"cmp"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// ShareURL is Share.canonicalUrl: the share's custom domain, else its path
// on the workspace's url, by its urlId when it has one.
func ShareURL(cfg Config, team, share *core.Record) string {
	if domain := share.GetString("domain"); domain != "" {
		return DomainURL(cfg, domain)
	}
	return TeamURL(cfg, team) + "/s/" + cmp.Or(share.GetString("urlId"), share.Id)
}

// PresentShareRecord is presentShare outside a request, such as for a live
// update or a webhook: for a team member who is not an admin, so without
// lastAccessedAt, with the share's collection, document and creator read
// from the database, deleted ones included.
func PresentShareRecord(app core.App, cfg Config, share *core.Record) map[string]any {
	m := present.ShareModels{
		Share:      share,
		Collection: present.Find(app, "collections", share.GetString("outlineCollectionId")),
		Document:   present.Find(app, "documents", share.GetString("documentId")),
		User:       present.Find(app, "users", share.GetString("userId")),
	}
	if team := present.Find(app, "teams", share.GetString("teamId")); team != nil {
		m.URL = ShareURL(cfg, team, share)
	}
	return present.Share(m, present.ShareOptions{})
}
