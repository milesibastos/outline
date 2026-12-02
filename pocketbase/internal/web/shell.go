package web

import (
	"cmp"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/pocketbase/pocketbase/core"
)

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
	if scannerPath.MatchString(p) || p == "/realtime/" {
		return notFound(e)
	}

	team, opts, err := s.workspace(e)
	if err != nil {
		return err
	}
	if to := s.workspaceRedirect(e, team); to != "" {
		return e.Redirect(http.StatusFound, to)
	}
	return s.render(e, opts)
}

// render is renderApp in server/routes/app.ts.
func (s *server) render(e *core.RequestEvent, opts renderOptions) error {
	page, err := s.indexHTML()
	if err != nil {
		e.App.Logger().Error("Failed to read the web app's index.html", "path", s.indexPath(), "error", err)
		return e.InternalServerError("The web app is not built.", nil)
	}

	appName := s.cfg.Public["APP_NAME"].(string)
	title := cmp.Or(opts.title, appName)
	description := cmp.Or(opts.description, defaultDescription)
	shortcutIcon := cmp.Or(opts.shortcutIcon, s.cfg.CDNURL+"/images/favicon-32.png")

	nonce := cspNonce(e)
	s.writeCSP(e, nonce, opts.scriptSrc)

	env := make(map[string]any, len(s.cfg.Public)+1)
	for k, v := range s.cfg.Public {
		env[k] = v
	}
	if _, ok := env["URL"]; !ok {
		origin := requestOrigin(e)
		env["URL"] = origin
		env["COLLABORATION_URL"] = collaborationURL(origin)
	}
	env["analytics"] = opts.analytics
	if opts.analytics == nil {
		env["analytics"] = []analytics{}
	}
	envJSON, _ := json.Marshal(env)
	environment := fmt.Sprintf("\n    <script nonce=\"%s\">\n      window.env = %s;\n    </script>\n  ", nonce, envJSON)

	slackAppID, _ := s.cfg.Public["SLACK_APP_ID"].(string)
	lang, _, _ := strings.Cut(s.cfg.Public["DEFAULT_LANGUAGE"].(string), "_")

	h := e.Response.Header()
	h.Set("Cache-Control", "no-cache, must-revalidate")
	h.Set("Expires", "-1")

	body := strings.NewReplacer(
		"{env}", environment,
		"{lang}", lang,
		"{title}", html.EscapeString(title),
		"{description}", html.EscapeString(description),
		"{content}", "",
		"{cdn-url}", s.cfg.CDNURL,
		"{head-tags}", s.headTags(shortcutIcon),
		"{slack-app-id}", slackAppID,
		"{script-tags}", s.scriptTags(nonce),
		"{csp-nonce}", nonce,
	).Replace(string(page))
	return e.HTML(http.StatusOK, body)
}

// headTags are the head tags renderApp adds outside of shares.
func (s *server) headTags(shortcutIcon string) string {
	cdn := s.cfg.CDNURL
	var b strings.Builder
	fmt.Fprintf(&b, `
    <meta name="robots" content="noindex, nofollow" />
    <link rel="canonical" href="" />
    <link
      rel="shortcut icon"
      type="image/png"
      href="%s"
      sizes="32x32"
    />
    `, html.EscapeString(shortcutIcon))
	b.WriteString(s.prefetchTags())
	b.WriteString(`
    <link rel="manifest" href="/static/manifest.webmanifest" />`)
	for _, size := range []string{"192", "512", "1024"} {
		fmt.Fprintf(&b, `
    <link
      rel="apple-touch-icon"
      type="image/png"
      href="%s/images/icon-maskable-%s.png"
      sizes="%sx%s"
    />`, cdn, size, size, size)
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
func (s *server) prefetchTags() string {
	var b strings.Builder
	preconnect := func(href string) {
		fmt.Fprintf(&b, `<link rel="preconnect" href="%s"/>`, html.EscapeString(href))
	}
	if s.cfg.csp.fileStorage == "s3" {
		if s.cfg.csp.s3AccelerateURL != "" {
			preconnect(s.cfg.csp.s3AccelerateURL)
		} else if s.cfg.csp.s3UploadBucketURL != "" {
			preconnect(s.cfg.csp.s3UploadBucketURL)
		}
	}
	if s.cfg.CDNURL != "" {
		preconnect(s.cfg.CDNURL)
	}
	if !s.cfg.isProduction() {
		return b.String()
	}
	m := s.manifest()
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

// scriptTags loads the client: the built entry in production, otherwise
// the Vite dev server with React refresh.
func (s *server) scriptTags(nonce string) string {
	if s.cfg.isProduction() {
		return fmt.Sprintf(`<script type="module" nonce="%s" src="%s/static/%s"></script>`,
			nonce, s.cfg.CDNURL, s.manifest()[entry].File)
	}
	vite := s.viteHost()
	return fmt.Sprintf(`<script type="module" nonce="%[1]s">
        import RefreshRuntime from "%[2]s/static/@react-refresh"
        RefreshRuntime.injectIntoGlobalHook(window)
        window.$RefreshReg$ = () => { }
        window.$RefreshSig$ = () => (type) => type
        window.__vite_plugin_react_preamble_installed__ = true
      </script>
      <script type="module" nonce="%[1]s" src="%[2]s/static/@vite/client"></script>
      <script type="module" nonce="%[1]s" src="%[2]s/static/%[3]s"></script>
    `, nonce, vite, entry)
}

// viteHost is the URL with the Vite dev server's port, PORT+1.
func (s *server) viteHost() string {
	u, _ := s.cfg.Public["URL"].(string)
	return strings.Replace(u, ":"+strconv.Itoa(s.cfg.Port), ":"+strconv.Itoa(s.cfg.Port+1), 1)
}

// indexPath is the page template: the build's copy in production, the
// source in server/static otherwise.
func (s *server) indexPath() string {
	if s.cfg.isProduction() {
		return filepath.Join(s.cfg.Root, "build", "app", "index.html")
	}
	return filepath.Join(s.cfg.Root, "server", "static", "index.html")
}

// indexHTML reads the template, once in production.
func (s *server) indexHTML() ([]byte, error) {
	if !s.cfg.isProduction() {
		return os.ReadFile(s.indexPath())
	}
	return s.index.load(func() ([]byte, error) { return os.ReadFile(s.indexPath()) })
}

// chunk is an entry of Vite's build manifest (readManifestFile.ts).
type chunk struct {
	File    string   `json:"file"`
	Imports []string `json:"imports"`
}

type viteManifest map[string]chunk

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

// manifest reads build/app/.vite/manifest.json, once. A missing manifest is
// empty, as in readManifestFile.
func (s *server) manifest() viteManifest {
	s.manifestOnce.Do(func() {
		s.manifestData = viteManifest{}
		b, err := os.ReadFile(filepath.Join(s.cfg.Root, "build", "app", ".vite", "manifest.json"))
		if err == nil {
			_ = json.Unmarshal(b, &s.manifestData)
		}
	})
	return s.manifestData
}

// cachedFile holds a file's content after the first successful read.
type cachedFile struct {
	mu   sync.Mutex
	data []byte
}

func (c *cachedFile) load(read func() ([]byte, error)) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.data != nil {
		return c.data, nil
	}
	b, err := read()
	if err == nil {
		c.data = b
	}
	return b, err
}

func requestOrigin(e *core.RequestEvent) string {
	scheme := "http"
	if e.IsTLS() || e.Request.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + e.Request.Host
}
