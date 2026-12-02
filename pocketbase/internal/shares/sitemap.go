package shares

import (
	"html"
	"net/http"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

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
	id, err := readShareID(b, "id", false)
	if err != nil {
		return err
	}
	team, err := h.requestTeam(e)
	if err != nil {
		return err
	}
	var teamID string
	if team != nil {
		teamID = team.Id
	}
	ps, err := loadPublic(e.App, id, "", "", teamID)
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
func (h *handlers) requestTeam(e *core.RequestEvent) (*core.Record, error) {
	share, err := RootShare(e, h.deps.Auth)
	if err != nil {
		return nil, err
	}
	if share != nil {
		return auth.LiveRecord(e.App, "teams", share.GetString("teamId"))
	}
	return auth.TeamForRequest(e, h.deps.Auth)
}

// RootShare is the shareDomains middleware: when cloud hosted, the
// published, unexpired share whose custom domain the request came to, in a
// workspace that is not suspended. It is nil otherwise.
func RootShare(e *core.RequestEvent, cfg auth.Config) (*core.Record, error) {
	host, base := auth.RequestHost(e), auth.BaseDomain(cfg)
	if !cfg.CloudHosted || host == "" || host == base || strings.HasSuffix(host, "."+base) {
		return nil, nil
	}
	share, err := findShare(e.App,
		dbx.HashExp{"domain": host, "published": true, "revokedAt": ""},
		dbx.Or(dbx.HashExp{"expiresAt": ""}, dbx.NewExp("[[expiresAt]] > {:now}", dbx.Params{"now": types.NowDateTime().String()})),
		dbx.NewExp("[[teamId]] IN (SELECT [[id]] FROM {{teams}} WHERE [[suspendedAt]] = '' AND [[deletedAt]] = '')"),
	)
	return share, err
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
