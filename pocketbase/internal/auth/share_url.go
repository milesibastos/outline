package auth

import (
	"cmp"

	"github.com/pocketbase/pocketbase/core"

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
	find := func(collection, id string) *core.Record {
		if id == "" {
			return nil
		}
		rec, _ := app.FindRecordById(collection, id)
		return rec
	}
	m := present.ShareModels{
		Share:      share,
		Collection: find("collections", share.GetString("outlineCollectionId")),
		Document:   find("documents", share.GetString("documentId")),
		User:       find("users", share.GetString("userId")),
	}
	if team := find("teams", share.GetString("teamId")); team != nil {
		m.URL = ShareURL(cfg, team, share)
	}
	return present.Share(m, present.ShareOptions{})
}
