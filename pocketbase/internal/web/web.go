// Package web serves Outline's web app from the Go server, in place of the
// Node server's non-API routes (server/routes/index.ts):
//
//   - The app shell (server/routes/app.ts): every GET that no other route
//     answers renders the index.html of the client build with window.env
//     (server/presenters/env.ts), the head tags, the script tags and a CSP
//     nonce. Paths probed by vulnerability scanners get a bare 404
//     (isInvalidAppPath) and unknown /api paths keep PocketBase's JSON 404.
//   - Assets (server/routes/assets.ts): /static from the Vite build (hashed,
//     immutable for a year, and a 400 for a missing file so CDNs keep older
//     versions), /images, /email and /fonts from public/ (seven days), and
//     /locales/{lng}.json without the entries that match their key, with an
//     ETag.
//   - Discovery (server/routes/discovery): /robots.txt, /opensearch.xml and a
//     404 for /sse.
//   - Response headers (server/middlewares/csp.ts, appHeaders.ts and the
//     helmet options in server/services/web.ts): the Content Security Policy
//     with a nonce per request, Referrer-Policy, X-DNS-Prefetch-Control and
//     Timing-Allow-Origin, on every route outside /api, /_ and the
//     collaboration and internal sidecar routes.
//
// The workspace is found as auth.TeamForRequest finds it. With public
// branding on, the shell carries its name, description and avatar, and its
// analytics integrations reach window.env and the script sources of the
// policy. When cloud hosted, a request for an existing workspace on another
// host is sent to the workspace's own URL.
//
// The files come from a checkout or release of Outline (Config.Root, the
// WEB_ROOT variable): build/app holds "yarn vite:build", public/ the static
// images and fonts, and shared/i18n/locales the translations. With NODE_ENV
// set to development the shell loads the client from the Vite dev server
// on PORT+1, as the Node server does.
//
// Not ported yet: public share pages (/s/..., server/routes/shares.ts), the
// embeds routes (/embeds/...), the OAuth discovery documents under
// /.well-known (they wait for the OAuth provider), and the sessions cookie
// that sends a cloud-hosted root domain to a signed-in workspace.
package web

import (
	"cmp"
	"mime"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// Config configures the web app routes.
type Config struct {
	// Auth finds the workspace of a request; its URL is the canonical URL.
	Auth auth.Config

	// Files signs the URL of a private workspace avatar.
	Files files.Config

	// Root is the directory holding build/app, public and
	// shared/i18n/locales (WEB_ROOT). When empty it is the working directory
	// or, if that has no public/ directory, its parent, so the server finds
	// the files when run from pocketbase/ in a checkout.
	Root string

	// Environment is NODE_ENV: production (the default), development or
	// test.
	Environment string

	// Port is the Node server's PORT (default 3000). In development the
	// client is loaded from the Vite dev server on Port+1.
	Port int

	// CDNURL serves /static, /images and /fonts from a CDN (CDN_URL).
	CDNURL string

	// Public is window.env: the variables the Node server marks @Public.
	// URL and COLLABORATION_URL are filled from the request when URL is not
	// set.
	Public map[string]any

	csp cspConfig
}

// ConfigFromEnv reads Config from the Node server's environment variables.
func ConfigFromEnv(authCfg auth.Config) Config {
	return configFromLookup(authCfg, files.ConfigFromEnv(), os.Getenv)
}

func configFromLookup(authCfg auth.Config, filesCfg files.Config, getenv func(string) string) Config {
	port, err := strconv.Atoi(getenv("PORT"))
	if err != nil || port <= 0 {
		port = 3000
	}
	cfg := Config{
		Auth:        authCfg,
		Files:       filesCfg,
		Root:        getenv("WEB_ROOT"),
		Environment: cmp.Or(getenv("NODE_ENV"), "production"),
		Port:        port,
		CDNURL:      strings.TrimSuffix(getenv("CDN_URL"), "/"),
	}
	cfg.Public = publicEnv(cfg, getenv)
	cfg.csp = cspConfigFromLookup(cfg, getenv)
	return cfg
}

// Register adds the web app routes to the app. The app shell answers every
// GET that no other route matches.
func Register(app core.App, cfg Config) {
	if cfg.Root == "" {
		cfg.Root = defaultRoot()
	}
	s := &server{cfg: cfg, locales: newLocales(cfg.Root)}
	// The Vite build's web app manifest, which Go's table lacks.
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")

	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		if cfg.isProduction() {
			if _, err := os.Stat(s.indexPath()); err != nil {
				se.App.Logger().Warn("The web app is not built: run \"yarn vite:build\" in WEB_ROOT", "path", s.indexPath())
			}
		}
		se.Router.Bind(s.headers())

		for _, dir := range []string{"images", "email", "fonts"} {
			se.Router.GET("/"+dir+"/{path...}", s.publicAsset(dir))
		}
		if cfg.isProduction() {
			se.Router.GET("/static/{path...}", s.staticAsset)
		}
		se.Router.GET("/locales/{file}", s.locale)
		se.Router.GET("/robots.txt", s.robots)
		se.Router.GET("/opensearch.xml", s.opensearch)
		se.Router.GET("/sse", notFound)

		// Bound for every method, as a GET-only pattern would conflict with
		// the method-less routes of other groups, such as /collaboration.
		se.Router.Any("/{path...}", s.app)
		return se.Next()
	})
}

type server struct {
	cfg     Config
	locales *locales
	index   cachedFile

	manifestOnce sync.Once
	manifestData viteManifest
}

func (c Config) isProduction() bool { return c.Environment == "production" }

func (c Config) isDevelopment() bool { return c.Environment == "development" }

// defaultRoot is the working directory, or its parent when the server runs
// from pocketbase/ in a checkout.
func defaultRoot() string {
	if _, err := os.Stat("public"); err == nil {
		return "."
	}
	if _, err := os.Stat(filepath.Join("..", "public")); err == nil {
		return ".."
	}
	return "."
}

func notFound(e *core.RequestEvent) error {
	return e.NoContent(404)
}
