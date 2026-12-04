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
//     Timing-Allow-Origin, on the routes of this package. The Node server
//     also sends them from /auth and /oauth, which only redirect.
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
// on PORT+1, as the Node server does. As in the Node server, the prefetch
// tags come from the build manifest as it is when the server starts. The
// entry chunk is read from it with index.html by the first request that
// finds both, so a build made after the server started is picked up.
//
// Public share pages (server/routes/shares.ts) are in share.go: /s/...,
// the legacy /share/... links, and a cloud-hosted share on its own domain.
// The pages that the editor frames to embed GitLab snippets, GitHub gists,
// Dropbox files and Pinterest boards (server/routes/embeds.ts) are in
// embeds.go: /embeds/gitlab, /embeds/github, /embeds/dropbox and
// /embeds/pinterest.
//
// Not ported yet: the sessions cookie that sends a cloud-hosted root domain
// to a signed-in workspace.
package web

import (
	"cmp"
	"mime"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/env"
	"github.com/milesibastos/outline/pocketbase/internal/files"
)

func init() {
	// The Vite build's web app manifest, which Go's table lacks.
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
}

// Config configures the web app routes.
type Config struct {
	// Auth finds the workspace of a request; its URL is the canonical URL.
	Auth auth.Config

	// Files signs the URL of a private workspace avatar and of the
	// attachments of a share's markdown, and limits imports.
	Files files.Config

	// Content converts a shared document to markdown, plain text and the
	// static HTML that bots get.
	Content content.Converter

	// Root is the directory holding build/app, public and
	// shared/i18n/locales (WEB_ROOT), and server/onboarding, which a new
	// workspace's Welcome collection is read from (see RootDir and
	// internal/onboarding). When empty it is the working directory
	// or, if only its parent has a public/ directory, the parent, so the
	// server finds the files when run from pocketbase/ in a checkout.
	Root string

	// Environment is NODE_ENV: production (the default), development or
	// test.
	Environment string

	// Port is the Node server's PORT (default 3000). In development the
	// client is loaded from the Vite dev server on Port+1.
	Port int

	// CDNURL serves /static, /images and /fonts from a CDN (CDN_URL).
	CDNURL string

	// getenv reads the other variables that window.env and the policy use.
	// Defaults to env.Get.
	getenv func(string) string
}

// ConfigFromEnv reads Config from the Node server's environment variables.
func ConfigFromEnv(authCfg auth.Config) Config {
	return configFromLookup(authCfg, files.ConfigFromEnv(), env.Get)
}

func configFromLookup(authCfg auth.Config, filesCfg files.Config, getenv func(string) string) Config {
	port, err := strconv.Atoi(getenv("PORT"))
	if err != nil || port <= 0 {
		port = 3000
	}
	return Config{
		Auth:        authCfg,
		Files:       filesCfg,
		Root:        getenv("WEB_ROOT"),
		Environment: cmp.Or(getenv("NODE_ENV"), "production"),
		Port:        port,
		CDNURL:      strings.TrimSuffix(getenv("CDN_URL"), "/"),
		getenv:      getenv,
	}
}

// Register adds the web app routes to the app. The app shell answers every
// GET that no other route matches.
func Register(app core.App, cfg Config) {
	s := newServer(cfg)

	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		if s.cfg.isProduction() {
			if _, err := os.Stat(s.indexPath()); err != nil {
				se.App.Logger().Warn("The web app is not built: run \"yarn vite:build\" in WEB_ROOT", "path", s.indexPath())
			}
		}
		headers := s.headers()
		get := func(pattern string, h func(*core.RequestEvent) error) {
			se.Router.GET(pattern, h).Bind(headers)
		}
		for _, dir := range []string{"images", "email", "fonts"} {
			get("/"+dir+"/{path...}", s.publicAsset(dir))
		}
		if s.cfg.isProduction() {
			get("/static/{path...}", s.staticAsset)
		}
		get("/locales/{file}", s.locale)
		get("/share/{path...}", legacyShare)
		get("/s/{path...}", s.sharePage)
		for path := range embedProviders {
			se.Router.GET(path, s.embed).Bind(headers, api.Envelope())
		}
		get("/robots.txt", s.robots)
		get("/opensearch.xml", s.opensearch)
		get("/sse", notFound)

		// socket.io's path; live updates use PocketBase's realtime API.
		get("/realtime/{$}", notFound)

		// Bound for every method, as a GET-only pattern would conflict with
		// the method-less routes of other groups, such as /collaboration.
		se.Router.Any("/{path...}", s.app).Bind(headers)
		return se.Next()
	})
}

// RootDir is Root, or the default directory when Root is empty.
func (c Config) RootDir() string {
	if c.Root != "" {
		return c.Root
	}
	return defaultRoot()
}

func (c Config) isProduction() bool { return c.Environment == "production" }

func (c Config) isDevelopment() bool { return c.Environment == "development" }

// defaultRoot is the working directory, or its parent when only the parent
// has public/, as when the server runs from pocketbase/ in a checkout.
func defaultRoot() string {
	if _, err := os.Stat("public"); err != nil {
		if _, err := os.Stat(filepath.Join("..", "public")); err == nil {
			return ".."
		}
	}
	return "."
}

func notFound(e *core.RequestEvent) error {
	return e.NoContent(404)
}
