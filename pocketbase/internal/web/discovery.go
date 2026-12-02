package web

import (
	"fmt"
	"net/http"

	"github.com/pocketbase/pocketbase/core"
)

// robotsTxt is robotsResponse in server/routes/discovery/robots.ts.
// Crawlers may fetch share pages, the share sitemap and attachment
// redirects; each page's robots meta tag controls indexing.
const robotsTxt = `
User-agent: *
Allow: /api/shares.sitemap
Allow: /api/attachments.redirect
Disallow: /api/
Disallow: /auth/
Disallow: /oauth/
Disallow: /mcp
Disallow: /sse
Disallow: /realtime
Disallow: /embeds/
Disallow: /settings
Disallow: /search
Disallow: /home
Disallow: /drafts
Disallow: /trash
Disallow: /archive
Disallow: /starred
Disallow: /templates
Disallow: /dashboard
Disallow: /create
Disallow: /logout
Disallow: /desktop-redirect
`

func (s *server) robots(e *core.RequestEvent) error {
	return e.String(http.StatusOK, robotsTxt)
}

// opensearch lets browsers register the installation as a search engine
// (server/routes/discovery/opensearch.ts).
func (s *server) opensearch(e *core.RequestEvent) error {
	name := s.cfg.Public["APP_NAME"]
	origin := requestOrigin(e)
	e.Response.Header().Set("Content-Type", "text/xml; charset=utf-8")
	e.Response.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", 7*24*60*60))
	return e.String(http.StatusOK, fmt.Sprintf(`
<OpenSearchDescription xmlns="http://a9.com/-/spec/opensearch/1.1/" xmlns:moz="http://www.mozilla.org/2006/browser/search/">
  <ShortName>%[1]s</ShortName>
  <Description>Search %[1]s</Description>
  <InputEncoding>UTF-8</InputEncoding>
  <Image width="16" height="16" type="image/x-icon">%[2]s/images/favicon-16.png</Image>
  <Url type="text/html" method="get" template="%[2]s/search/{searchTerms}?ref=opensearch"/>
  <moz:SearchForm>%[2]s/search</moz:SearchForm>
</OpenSearchDescription>
`, name, origin))
}
