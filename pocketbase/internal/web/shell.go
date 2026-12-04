package web

import (
	"cmp"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/env"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
)

// server holds what the routes derive from Config once, at startup.
type server struct {
	cfg     Config
	locales *locales

	// public is window.env without the values that vary by request.
	public                    map[string]any
	appName, lang, slackAppID string
	csp                       cspPolicy
	timingAllowOrigin         string

	// headTail are the head tags after the shortcut icon.
	headTail string
	viteURL  string

	// canonicalHost is the URL setting's hostname.
	canonicalHost string

	// index is the page template and entryFile the built entry chunk. In
	// production they are read together by the first request that finds
	// both, so a build made after the server started is picked up.
	indexMu   sync.Mutex
	index     []byte
	entryFile string
}

func newServer(cfg Config) *server {
	if cfg.getenv == nil {
		cfg.getenv = env.Get
	}
	cfg.Root = cfg.RootDir()
	cfg.Auth.URL = strings.TrimSuffix(cfg.Auth.URL, "/")

	s := &server{
		cfg:        cfg,
		locales:    newLocales(cfg.Root),
		appName:    cmp.Or(cfg.Auth.AppName, "Outline"),
		slackAppID: cfg.getenv("SLACK_APP_ID"),
		viteURL:    strings.Replace(cfg.Auth.URL, ":"+strconv.Itoa(cfg.Port), ":"+strconv.Itoa(cfg.Port+1), 1),
	}
	language := cmp.Or(cfg.Auth.DefaultLanguage, "en_US")

	// unicodeCLDRtoISO639
	s.lang, _, _ = strings.Cut(language, "_")
	s.public = publicEnv(cfg, s.appName, language)
	s.csp = newCSPPolicy(cfg, s.viteURL)
	s.timingAllowOrigin = cfg.Auth.URL
	if cfg.getenv("SENTRY_DSN") != "" {
		s.timingAllowOrigin += ", https://sentry.io"
	}
	if u, err := url.Parse(cfg.Auth.URL); err == nil {
		s.canonicalHost = strings.ToLower(u.Hostname())
	}

	s.headTail = s.prefetchTags(readManifest(cfg.Root)) + s.staticHeadTags()
	return s
}

// renderOptions are AppRenderOptions in server/routes/app.ts, for the parts
// this server renders so far.
type renderOptions struct {
	title        string
	description  string
	shortcutIcon string

	// analytics are window.env.analytics: the service and settings of the
	// workspace's analytics integrations.
	analytics []analytics

	// scriptSrc are the analytics script sources the policy must allow.
	scriptSrc []string

	// status is the response's status, 200 when zero.
	status int

	// branding is the workspace's publicBranding preference.
	branding bool

	// shareID is set on a public share page: the share's id or urlId from
	// the path, or the id of the share on the request's custom domain,
	// when rootShare.
	shareID   string
	rootShare bool

	canonical     string
	allowIndexing bool

	// markdownURL is the page's markdown form, advertised when set.
	markdownURL string

	// content is server-rendered HTML for the page's body, which only bots
	// get on share pages.
	content string

	// siteName and image are the workspace's on a share page with public
	// branding.
	siteName, image string

	// framable lets other sites embed the page.
	framable bool
}

type analytics struct {
	Service  string          `json:"service"`
	Settings json.RawMessage `json:"settings"`
}

const (
	defaultDescription = "A modern team knowledge base for your internal documentation, product specs, support answers, meeting notes, onboarding, & more…"
	entry              = "app/index.tsx"
	editorEntry        = "app/editor/index.tsx"
)

// scannerPath matches paths probed by vulnerability scanners
// (isInvalidAppPath in server/utils/url.ts).
var scannerPath = regexp.MustCompile(`(?i)` + strings.Join([]string{
	`^/(?:cgi-bin|wp-admin|wp-content|wp-includes|wp-json|wp-login\.php|wordpress|xmlrpc\.php|phpmyadmin|pma|myadmin|owa|autodiscover|actuator|vendor|webdav|cms|drupal|joomla|magento|laravel|adminer|console|server-status|server-info|HNAP1|boaform|hudson|jenkins)(?:/|$)`,
	`\.(?:php|asp|aspx|jsp|cgi|env|sql|bak|swp|htaccess|htpasswd)(?:$|[/?])`,
	`^/\.(?:well-known|env|git|svn|aws|ssh|DS_Store)`,
}, "|"))

// app is the catch-all route of server/routes/app.ts.
func (s *server) app(e *core.RequestEvent) error {
	p := e.Request.URL.Path
	if (e.Request.Method != http.MethodGet && e.Request.Method != http.MethodHead) ||
		p == "/api" || strings.HasPrefix(p, "/api/") {
		return e.NotFoundError("", nil)
	}
	if scannerPath.MatchString(p) {
		return notFound(e)
	}
	if answered, err := s.rootSharePage(e); answered {
		return err
	}

	team, err := auth.TeamForRequest(e, s.cfg.Auth)
	if err != nil {
		return internalError(e, "Failed to find the request's workspace", err)
	}
	if to := s.workspaceRedirect(e, team); to != "" {
		return e.Redirect(http.StatusFound, to)
	}
	opts, err := s.renderOptions(e, team)
	if err != nil {
		return internalError(e, "Failed to load the workspace's render options", err)
	}
	return s.render(e, opts)
}

// internalError logs err and answers with a 500, as the API routes do for
// errors they do not know, where PocketBase would answer with a 400.
func internalError(e *core.RequestEvent, msg string, err error) error {
	e.App.Logger().Error(msg, "path", e.Request.URL.Path, "error", err)
	return e.InternalServerError("", nil)
}

// render is renderApp in server/routes/app.ts.
func (s *server) render(e *core.RequestEvent, opts renderOptions) error {
	page, entryFile, err := s.indexHTML()
	if err != nil {
		e.App.Logger().Error("Failed to read the web app's build", "path", s.indexPath(), "error", err)
		return e.InternalServerError("The web app is not built.", nil)
	}

	if len(opts.scriptSrc) > 0 || opts.framable {
		s.writeCSP(e, cspSources{script: opts.scriptSrc}, opts.framable)
	}
	if opts.framable {
		e.Response.Header().Del("X-Frame-Options")
	}
	nonce := cspNonce(e)

	env := maps.Clone(s.public)
	if _, ok := env["URL"]; !ok {
		origin := requestOrigin(e)
		env["URL"] = origin
		if _, ok := env["COLLABORATION_URL"]; !ok {
			env["COLLABORATION_URL"] = collaborationURL(origin)
		}
	}
	env["EMAIL_ENABLED"] = mail.Enabled(e.App) || s.cfg.isDevelopment()
	env["analytics"] = opts.analytics
	if opts.analytics == nil {
		env["analytics"] = []analytics{}
	}
	if opts.shareID != "" {
		env["isShare"] = true
		if opts.rootShare {
			env["ROOT_SHARE_ID"] = opts.shareID
		}
	}
	envJSON, _ := json.Marshal(env)

	title := cmp.Or(opts.title, s.appName)
	description := cmp.Or(opts.description, defaultDescription)
	h := e.Response.Header()
	if opts.markdownURL != "" {
		h.Set("Link", "<"+opts.markdownURL+`>; rel="alternate"; type="text/markdown"`)
	}
	noCache(h)

	body := strings.NewReplacer(
		"{env}", fmt.Sprintf("\n    <script nonce=\"%s\">\n      window.env = %s;\n    </script>\n  ", nonce, envJSON),
		"{lang}", s.lang,
		"{title}", html.EscapeString(title),
		"{description}", html.EscapeString(description),
		"{content}", opts.content,
		"{cdn-url}", s.cfg.CDNURL,
		"{head-tags}", s.headTags(cmp.Or(opts.shortcutIcon, s.cfg.CDNURL+"/images/favicon-32.png"), title, description, opts),
		"{slack-app-id}", s.slackAppID,
		"{script-tags}", s.scriptTags(nonce, entryFile),
		"{csp-nonce}", nonce,
	).Replace(string(page))
	return e.HTML(cmp.Or(opts.status, http.StatusOK), body)
}

// headTags are the head tags of renderApp: on a share page its indexing,
// canonical URL, markdown form, social tags and sitemap, elsewhere the
// prefetch, manifest, icon and search tags.
func (s *server) headTags(shortcutIcon, title, description string, opts renderOptions) string {
	robots := "noindex, nofollow"
	if opts.allowIndexing {
		robots = "index, follow"
	}
	var b strings.Builder
	fmt.Fprintf(&b, `
    <meta name="robots" content="%s" />
    <link rel="canonical" href="%s" />
    `, robots, html.EscapeString(opts.canonical))
	if opts.markdownURL != "" {
		fmt.Fprintf(&b, `<link rel="alternate" type="text/markdown" href="%s" />`, html.EscapeString(opts.markdownURL))
	}
	fmt.Fprintf(&b, `
    <link
      rel="shortcut icon"
      type="image/png"
      href="%s"
      sizes="32x32"
    />
    `, html.EscapeString(shortcutIcon))
	if opts.shareID == "" {
		return b.String() + s.headTail
	}
	b.WriteString(socialMetaTags(title, description, opts.canonical, cmp.Or(opts.siteName, s.appName), opts.image))
	fmt.Fprintf(&b, `
    <link rel="sitemap" type="application/xml" href="/api/shares.sitemap?id=%s">
    `, html.EscapeString(url.QueryEscape(opts.shareID)))
	return b.String()
}

// socialMetaTags are the Open Graph and Twitter card tags of a share page,
// without the empty ones (socialMetaTags in server/routes/app.ts).
func socialMetaTags(title, description, url, siteName, image string) string {
	tags := [][3]string{
		{"property", "og:type", "article"},
		{"property", "og:site_name", siteName},
		{"property", "og:title", title},
		{"property", "og:description", description},
		{"property", "og:url", url},
		{"property", "og:image", image},
		{"name", "twitter:card", "summary"},
		{"name", "twitter:title", title},
		{"name", "twitter:description", description},
		{"name", "twitter:image", image},
	}
	var lines []string
	for _, t := range tags {
		if t[2] != "" {
			lines = append(lines, fmt.Sprintf(`<meta %s="%s" content="%s" />`, t[0], t[1], html.EscapeString(t[2])))
		}
	}
	return strings.Join(lines, "\n    ")
}

// staticHeadTags are the manifest, icon and search tags.
func (s *server) staticHeadTags() string {
	var b strings.Builder
	b.WriteString(`
    <link rel="manifest" href="/static/manifest.webmanifest" />`)
	for _, size := range []string{"192", "512", "1024"} {
		fmt.Fprintf(&b, `
    <link
      rel="apple-touch-icon"
      type="image/png"
      href="%s/images/icon-maskable-%s.png"
      sizes="%sx%s"
    />`, s.cfg.CDNURL, size, size, size)
	}
	b.WriteString(`
    <link
      rel="search"
      type="application/opensearchdescription+xml"
      href="/opensearch.xml"
      title="Outline"
    />
    `)
	return b.String()
}

// prefetchTags is server/utils/prefetchTags.tsx: preconnects to the upload
// bucket and CDN, and in production prefetches the entry chunks of the app
// and the editor.
func (s *server) prefetchTags(m viteManifest) string {
	var b strings.Builder
	preconnect := func(href string) {
		if href != "" {
			fmt.Fprintf(&b, `<link rel="preconnect" href="%s"/>`, html.EscapeString(href))
		}
	}
	if s.cfg.getenv("FILE_STORAGE") == "s3" {
		preconnect(cmp.Or(s.cfg.getenv("AWS_S3_ACCELERATE_URL"), s.cfg.getenv("AWS_S3_UPLOAD_BUCKET_URL")))
	}
	preconnect(s.cfg.CDNURL)
	if !s.cfg.isProduction() {
		return b.String()
	}
	for _, file := range append(m.chunkFiles(entry), m.chunkFiles(editorEntry)...) {
		as := ""
		switch {
		case strings.HasSuffix(file, ".js"):
			as = "script"
		case strings.HasSuffix(file, ".css"):
			as = "style"
		default:
			continue
		}
		fmt.Fprintf(&b, `<link rel="prefetch" href="%s/static/%s" as="%s" crossorigin="anonymous"/>`,
			s.cfg.CDNURL, html.EscapeString(file), as)
	}
	return b.String()
}

// scriptTags loads the client: the built entry chunk entryFile in
// production, otherwise the Vite dev server with React refresh.
func (s *server) scriptTags(nonce, entryFile string) string {
	if s.cfg.isProduction() {
		return fmt.Sprintf(`<script type="module" nonce="%s" src="%s/static/%s"></script>`,
			nonce, s.cfg.CDNURL, entryFile)
	}
	return fmt.Sprintf(`<script type="module" nonce="%[1]s">
        import RefreshRuntime from "%[2]s/static/@react-refresh"
        RefreshRuntime.injectIntoGlobalHook(window)
        window.$RefreshReg$ = () => { }
        window.$RefreshSig$ = () => (type) => type
        window.__vite_plugin_react_preamble_installed__ = true
      </script>
      <script type="module" nonce="%[1]s" src="%[2]s/static/@vite/client"></script>
      <script type="module" nonce="%[1]s" src="%[2]s/static/%[3]s"></script>
    `, nonce, s.viteURL, entry)
}

// indexPath is the page template: the build's copy in production, the
// source in server/static otherwise.
func (s *server) indexPath() string {
	if s.cfg.isProduction() {
		return filepath.Join(s.cfg.Root, "build", "app", "index.html")
	}
	return filepath.Join(s.cfg.Root, "server", "static", "index.html")
}

// indexHTML reads the template and, in production, the file of the built
// entry chunk from the manifest (readManifestFile in app.ts). In production
// both are kept once read.
func (s *server) indexHTML() ([]byte, string, error) {
	if !s.cfg.isProduction() {
		b, err := os.ReadFile(s.indexPath())
		return b, "", err
	}
	s.indexMu.Lock()
	defer s.indexMu.Unlock()
	if s.index == nil {
		b, err := os.ReadFile(s.indexPath())
		if err != nil {
			return nil, "", err
		}
		file := readManifest(s.cfg.Root)[entry].File
		if file == "" {
			return nil, "", fmt.Errorf("the build manifest has no %s chunk", entry)
		}
		s.index, s.entryFile = b, file
	}
	return s.index, s.entryFile, nil
}

// chunk is an entry of Vite's build manifest (readManifestFile.ts).
type chunk struct {
	File    string   `json:"file"`
	Imports []string `json:"imports"`
}

type viteManifest map[string]chunk

// readManifest reads build/app/.vite/manifest.json. A missing manifest is
// empty, as in readManifestFile.
func readManifest(root string) viteManifest {
	m := viteManifest{}
	if b, err := os.ReadFile(filepath.Join(root, "build", "app", ".vite", "manifest.json")); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

// chunkFiles is returnFileAndImportsFromManifest in prefetchTags.tsx: the
// chunk's file and the files of the chunks it imports.
func (m viteManifest) chunkFiles(name string) []string {
	c, ok := m[name]
	if !ok {
		return nil
	}
	out := []string{c.File}
	for _, imp := range c.Imports {
		if f := m[imp].File; f != "" {
			out = append(out, f)
		}
	}
	return out
}

// noCache sets the headers that keep a page from being cached.
func noCache(h http.Header) {
	h.Set("Cache-Control", "no-cache, must-revalidate")
	h.Set("Expires", "-1")
}

func requestOrigin(e *core.RequestEvent) string {
	return api.RequestScheme(e) + "://" + e.Request.Host
}
