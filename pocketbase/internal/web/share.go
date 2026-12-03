package web

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/shares"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// This file ports the public share pages of server/routes/shares.ts and
// renderShare in server/routes/app.ts. Not ported yet: the content rendered
// into the page for bots (DocumentHelper.toStaticHTML), which needs a
// static HTML conversion from the sidecar.

// markdownLinkExpiry is how long the attachment links of a share's markdown
// form work (signedUrls: 86400).
const markdownLinkExpiry = 24 * time.Hour

// legacyShare redirects the old /share/... links to /s/..., keeping the
// path's escapes.
func legacyShare(e *core.RequestEvent) error {
	to := "/s" + strings.TrimPrefix(e.Request.URL.EscapedPath(), "/share")
	if q := e.Request.URL.RawQuery; q != "" {
		to += "?" + q
	}
	return e.Redirect(http.StatusMovedPermanently, to)
}

// sharePath is a share page's path: /s/:shareId(.:format),
// /s/:shareId/doc/:documentSlug(.:format) or /s/:shareId/*.
type sharePath struct {
	shareID, documentSlug, format string
}

// parseSharePath reads a share page's path. A trailing slash is optional,
// as in the Koa router.
func parseSharePath(p string) sharePath {
	parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(p, "/s/"), "/"), "/")
	split := func(s string) (string, string) {
		if i := strings.LastIndex(s, "."); i > 0 {
			return s[:i], s[i+1:]
		}
		return s, ""
	}
	sp := sharePath{shareID: parts[0]}
	switch {
	case len(parts) == 1:
		sp.shareID, sp.format = split(parts[0])
	case len(parts) == 3 && parts[1] == "doc" && parts[2] != "":
		sp.documentSlug, sp.format = split(parts[2])
	}
	return sp
}

// sharePage serves /s/... (renderShare), for the share on the request's
// custom domain when there is one.
func (s *server) sharePage(e *core.RequestEvent) error {
	sp := parseSharePath(e.Request.URL.Path)
	root, err := shares.RootShare(e, s.cfg.Auth)
	if err != nil {
		return internalError(e, "Failed to find the request's share", err)
	}
	if root != nil {
		sp.shareID = root.Id
	}
	return s.renderShare(e, sp, root)
}

// rootSharePage serves the paths of a share on its own custom domain:
// the share at /, its documents at /doc/:documentSlug and its sitemap. It
// reports whether it answered.
func (s *server) rootSharePage(e *core.RequestEvent) (bool, error) {
	p := e.Request.URL.Path
	root, err := shares.RootShare(e, s.cfg.Auth)
	switch {
	case err != nil:
		return true, internalError(e, "Failed to find the request's share", err)
	case p == "/sitemap.xml" && root == nil:
		return true, notFound(e)
	case root == nil:
		return false, nil
	case p == "/sitemap.xml":
		return true, e.Redirect(http.StatusFound, "/api/shares.sitemap?id="+url.QueryEscape(root.Id))
	case p == "/":
		return true, s.renderShare(e, sharePath{shareID: root.Id}, root)
	}
	if slug, ok := strings.CutPrefix(strings.TrimSuffix(p, "/"), "/doc/"); ok && slug != "" && !strings.Contains(slug, "/") {
		return true, s.renderShare(e, sharePath{shareID: root.Id, documentSlug: slug}, root)
	}
	return true, notFound(e)
}

// renderShare is renderShare in server/routes/app.ts: the app shell with the
// share's title, description and tags, or its markdown form. root is the
// share on the request's custom domain, nil for none. A share that cannot
// be shown gets the plain shell with a 404.
func (s *server) renderShare(e *core.RequestEvent, sp sharePath, root *core.Record) error {
	e.Response.Header().Add("Vary", "Accept")

	team, err := shares.RequestTeam(e, s.cfg.Auth, root)
	if err != nil {
		return internalError(e, "Failed to find the request's workspace", err)
	}

	// Any error loading the share is a 404. Errors other than the API's,
	// such as a failed query, are logged too.
	page, err := shares.LoadPage(e.App, team, sp.shareID, sp.documentSlug)
	var apiErr *api.Error
	if err != nil && !errors.As(err, &apiErr) {
		e.App.Logger().Error("Failed to load a share page", "path", e.Request.URL.Path, "error", err)
	}
	isBot := auth.IsBot(e.Request.UserAgent())
	if page != nil {
		team = page.Team

		// The urlId may change at any time, so the redirect is temporary. It
		// keeps the document, format and query asked for, so a link into a
		// shared tree under the share's uuid still opens that document.
		if _, isUUID := urls.CanonicalUUID(sp.shareID); isUUID && root == nil && page.Share.GetString("urlId") != "" {
			to := page.URL(s.cfg.Auth)
			if sp.documentSlug != "" {
				to += "/doc/" + url.PathEscape(sp.documentSlug)
			}
			if sp.format != "" {
				to += "." + url.PathEscape(sp.format)
			}
			if q := e.Request.URL.RawQuery; q != "" {
				to += "?" + q
			}
			return e.Redirect(http.StatusTemporaryRedirect, to)
		}
		if !isBot {
			if err := shares.RecordView(e.App, page.Share); err != nil {
				return internalError(e, "Failed to count a share view", err)
			}
		}
		if (page.Document != nil || page.Collection != nil) && prefersMarkdown(e.Request, sp.format) {
			return s.shareMarkdown(e, page)
		}
	}

	opts, err := s.renderOptions(e, team)
	if err != nil {
		return internalError(e, "Failed to load the workspace's render options", err)
	}
	opts.shareID, opts.rootShare = sp.shareID, root != nil
	opts.framable = true
	if team != nil {
		prevent, _ := policy.TeamPreference(team, "preventDocumentEmbedding").(bool)
		opts.framable = !prevent
		if opts.branding {
			opts.siteName = team.GetString("name")
			if opts.shortcutIcon != "" {
				opts.image = absoluteURL(s.cfg.Auth.URL, opts.shortcutIcon)
			}
		}
	}
	if page == nil {
		opts.status = http.StatusNotFound
		return s.render(e, opts)
	}

	p := &present.Presenter{App: e.App, Content: s.cfg.Content}
	switch {
	case page.Document != nil:
		opts.title = page.Document.GetString("title")
		opts.description = cmp.Or(p.Summary(e.Request.Context(), page.Document), opts.description)
	case page.Collection != nil:
		opts.title = page.Collection.GetString("name")
	}

	// Only bots read the server-rendered content, so it is skipped for
	// others. A page that cannot be rendered is served without it.
	if isBot && (page.Document != nil || page.Collection != nil) {
		opts.content, err = p.StaticHTML(e.Request.Context(), page.Document, page.Collection, func(key string) (string, error) {
			return s.cfg.Files.SignedURL(key, present.SignedURLExpiry)
		})
		if err != nil {
			e.App.Logger().Error("Failed to render a share's content", "path", e.Request.URL.Path, "error", err)
		}
	}
	opts.canonical = page.URL(s.cfg.Auth)
	if sp.documentSlug != "" {
		opts.canonical += page.DocumentPath()
	}
	opts.allowIndexing = page.Share.GetBool("allowIndexing")

	// Only the canonical paths, without a format, have a markdown form.
	path := e.Request.URL.Path
	canonical := path == "/s/"+sp.shareID || (sp.documentSlug != "" && path == "/s/"+sp.shareID+"/doc/"+sp.documentSlug)
	if canonical && root == nil && (page.Document != nil || page.Collection != nil) {
		opts.markdownURL = requestOrigin(e) + path + ".md"
	}
	return s.render(e, opts)
}

// shareMarkdown answers with the markdown form of a share page, with links
// to the child documents a share that includes them lists.
func (s *server) shareMarkdown(e *core.RequestEvent, page *shares.Page) error {
	p := &present.Presenter{App: e.App, Content: s.cfg.Content}
	md, err := p.PublicMarkdown(e.Request.Context(), page.Document, page.Collection, func(key string) (string, error) {
		return s.cfg.Files.SignedURL(key, markdownLinkExpiry)
	})
	if err != nil {
		return internalError(e, "Failed to convert a share to markdown", err)
	}
	if children := page.Children(s.cfg.Auth); len(children) > 0 {
		lines := make([]string, len(children))
		for i, c := range children {
			lines[i] = "- [" + c.Title + "](" + c.URL + ")"
		}
		md += "\n\n---\n\n**Documents**\n\n" + strings.Join(lines, "\n")
	}
	noCache(e.Response.Header())
	return e.Blob(http.StatusOK, "text/markdown; charset=utf-8", []byte(md))
}

// absoluteURL is new URL(ref, base).
func absoluteURL(base, ref string) string {
	b, err := url.Parse(base)
	if err != nil {
		return ref
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return b.ResolveReference(r).String()
}

// prefersMarkdown is whether a share page answers with markdown: a .md path,
// or an Accept header that ranks text/markdown above text/html
// (ctx.accepts("text/markdown", "text/html")).
func prefersMarkdown(r *http.Request, format string) bool {
	if format == "md" {
		return true
	}
	accept := r.Header.Get("Accept")
	if !strings.Contains(accept, "text/markdown") {
		return false
	}
	md, html := acceptRank(accept, "text/markdown"), acceptRank(accept, "text/html")
	return md.q > 0 && md.better(html)
}

// rank is how an Accept header ranks a media type: its quality, how
// specific the matching entry is and where it is.
type rank struct {
	q           float64
	specificity int
	index       int
}

func (a rank) better(b rank) bool {
	if a.q != b.q {
		return a.q > b.q
	}
	if a.specificity != b.specificity {
		return a.specificity > b.specificity
	}
	return a.index <= b.index
}

// acceptRank finds the Accept entry that best matches the media type, as
// the negotiator package does.
func acceptRank(accept, mediaType string) rank {
	typ, sub, _ := strings.Cut(mediaType, "/")
	best := rank{index: -1}
	for i, entry := range strings.Split(accept, ",") {
		params := strings.Split(strings.TrimSpace(entry), ";")
		t, s, _ := strings.Cut(strings.ToLower(strings.TrimSpace(params[0])), "/")
		q := 1.0
		for _, p := range params[1:] {
			if v, ok := strings.CutPrefix(strings.TrimSpace(p), "q="); ok {
				q, _ = strconv.ParseFloat(v, 64)
			}
		}
		specificity := 0
		switch {
		case t == typ && s == sub:
			specificity = 2
		case t == typ && s == "*":
			specificity = 1
		case t == "*" && s == "*":
		default:
			continue
		}
		if best.index < 0 || specificity > best.specificity || (specificity == best.specificity && q > best.q) {
			best = rank{q: q, specificity: specificity, index: i}
		}
	}
	if best.index < 0 {
		return rank{index: 1 << 30}
	}
	return best
}
