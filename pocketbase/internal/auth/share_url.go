package auth

import (
	"cmp"

	"github.com/pocketbase/pocketbase/core"
)

// ShareURL is Share.canonicalUrl: the share's custom domain, else its path
// on the workspace's url, by its urlId when it has one.
func ShareURL(cfg Config, team, share *core.Record) string {
	if domain := share.GetString("domain"); domain != "" {
		return DomainURL(cfg, domain)
	}
	return TeamURL(cfg, team) + "/s/" + cmp.Or(share.GetString("urlId"), share.Id)
}
