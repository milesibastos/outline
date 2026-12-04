package shares

import (
	"html"
	"net/http"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
)

// --- shares.sitemap --------------------------------------------------------

// sitemap answers the sitemap of an indexable share's tree.
func (h *handlers) sitemap(e *core.RequestEvent) error {
	b, err := api.ReadBody(e)
	if err != nil {
		return err
	}
	id, err := ReadID(b, "id", false)
	if err != nil {
		return err
	}
	team, err := requestTeam(e, h.deps.Auth)
	if err != nil {
		return err
	}
	ps, err := loadPublic(e.App, id, "", "", teamID(team))
	if err != nil {
		return err
	}
	if !ps.share.GetBool("allowIndexing") {
		return e.NoContent(http.StatusNotFound)
	}
	base := auth.TeamURL(h.deps.Auth, ps.team) + "/s/" + id
	if domain := ps.share.GetString("domain"); domain != "" {
		base = "https://" + domain
	}
	e.Response.Header().Set("Content-Type", "application/xml")
	return e.String(http.StatusOK, sitemapXML(ps.tree, base))
}

// requestTeam is getTeamFromContext behind the shareDomains middleware: on
// a share's custom domain, the share's workspace.
func requestTeam(e *core.RequestEvent, cfg auth.Config) (*core.Record, error) {
	root, err := RootShare(e, cfg)
	if err != nil {
		return nil, err
	}
	return RequestTeam(e, cfg, root)
}

// RequestTeam is requestTeam for a request whose root share, from
// RootShare, is known: its workspace, or else the request's.
func RequestTeam(e *core.RequestEvent, cfg auth.Config, root *core.Record) (*core.Record, error) {
	if root != nil {
		return auth.LiveRecord(e.App, "teams", root.GetString("teamId"))
	}
	return auth.TeamForRequest(e, cfg)
}

// RootShare is the shareDomains middleware: when cloud hosted, the
// published, unexpired share whose custom domain the request came to, in a
// workspace that is not suspended. It is nil otherwise.
func RootShare(e *core.RequestEvent, cfg auth.Config) (*core.Record, error) {
	host := auth.RequestHost(e)
	if !cfg.CloudHosted || host == "" || !auth.IsCustomDomain(cfg, host) {
		return nil, nil
	}
	return findShare(e.App,
		dbx.HashExp{"domain": host, "published": true, "revokedAt": ""},
		notExpired(),
		dbx.NewExp("[[teamId]] IN (SELECT [[id]] FROM {{teams}} WHERE [[suspendedAt]] = '' AND [[deletedAt]] = '')"),
	)
}

// sitemapXML is navigationNodeToSitemap: the urls of the tree's nodes under
// base.
func sitemapXML(tree *node, base string) string {
	var lines []string
	var walk func(n *node)
	walk = func(n *node) {
		lines = append(lines, "  <url><loc>"+html.EscapeString(base+n.URL)+"</loc><changefreq>weekly</changefreq></url>")
		for _, c := range n.Children {
			walk(c)
		}
	}
	if tree != nil {
		walk(tree)
	}
	return "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<urlset xmlns=\"http://www.sitemaps.org/schemas/sitemap/0.9\">\n" +
		strings.Join(lines, "\n") + "\n</urlset>"
}
