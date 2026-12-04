package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/collab"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Tests ported from server/routes/index.test.ts and workspace.test.ts. The
// share page cases are in share_test.go; the embed and OAuth discovery
// cases wait for those routes.

// repoRoot is the Outline checkout holding this module.
var repoRoot, _ = filepath.Abs(filepath.Join("..", "..", ".."))

// fixtureRoot builds a WEB_ROOT with a client build: the real page template
// and a manifest, and the checkout's public/ and translations.
func fixtureRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(name, content string) {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	index, err := os.ReadFile(filepath.Join(repoRoot, "server", "static", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	write("build/app/index.html", string(index))
	write("server/static/index.html", string(index))
	write("build/app/.vite/manifest.json", `{
		"app/index.tsx": {"file": "assets/index.abc123.js", "imports": ["_vendor.js"]},
		"_vendor.js": {"file": "assets/vendor.def456.js"},
		"app/editor/index.tsx": {"file": "assets/editor.789.js", "imports": ["_style.css"]},
		"_style.css": {"file": "assets/style.012.css"}
	}`)
	write("build/app/assets/index.abc123.js", "console.log(1)")
	write("build/app/sw.js", "self.skipWaiting()")
	write("build/app/manifest.webmanifest", `{"name":"Outline"}`)
	for _, dir := range []string{"public", "shared"} {
		if err := os.Symlink(filepath.Join(repoRoot, dir), filepath.Join(root, dir)); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

type fixture struct {
	t       *testing.T
	app     core.App
	handler http.Handler
}

// newFixture registers the web routes, with the sign-in and collaboration
// routes they share the router with, for the environment env.
func newFixture(t *testing.T, env map[string]string) *fixture {
	t.Helper()
	if _, ok := env["URL"]; !ok {
		env["URL"] = "https://outline.example.com"
	}
	if _, ok := env["WEB_ROOT"]; !ok {
		env["WEB_ROOT"] = fixtureRoot(t)
	}
	getenv := func(k string) string { return env[k] }
	authCfg := auth.Config{URL: env["URL"], CloudHosted: env["DEPLOYMENT"] == "hosted", DefaultLanguage: env["DEFAULT_LANGUAGE"]}

	app := testutil.App(t)
	auth.Register(app, authCfg, nil)
	collab.Register(app, collab.Config{})
	cfg := configFromLookup(authCfg, files.Config{SecretKey: "secret", URL: env["URL"]}, getenv)
	cfg.Content = &content.Stub{}
	Register(app, cfg)
	return &fixture{t: t, app: app, handler: testutil.Handler(t, app)}
}

func (f *fixture) do(method, path string, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.Host = "outline.example.com"
	for k, v := range header {
		req.Header[k] = v
	}
	if h := header.Get("Host"); h != "" {
		req.Host = h
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func (f *fixture) get(path string) *httptest.ResponseRecorder {
	return f.do(http.MethodGet, path, nil)
}

func expectStatus(t *testing.T, res *httptest.ResponseRecorder, status int) {
	t.Helper()
	if res.Code != status {
		t.Fatalf("status = %d, want %d: %s", res.Code, status, res.Body.String())
	}
}

var windowEnv = regexp.MustCompile(`window\.env = (.*);`)

func pageEnv(t *testing.T, body string) map[string]any {
	t.Helper()
	m := windowEnv.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no window.env in %s", body)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(m[1]), &env); err != nil {
		t.Fatal(err)
	}
	return env
}

func TestAppShell(t *testing.T) {
	f := newFixture(t, map[string]string{"SECRET_KEY": "s3cr3t", "SLACK_APP_ID": "A1", "DEFAULT_LANGUAGE": "de_DE"})

	for _, path := range []string{"/", "/login", "/some-app-route"} {
		t.Run(path, func(t *testing.T) {
			res := f.get(path)
			expectStatus(t, res, http.StatusOK)
			body := res.Body.String()

			// "prevents indexing of the app shell"
			if !strings.Contains(body, `<meta name="robots" content="noindex, nofollow" />`) {
				t.Fatal("missing robots meta tag")
			}
			if got := res.Header().Get("Cache-Control"); got != "no-cache, must-revalidate" {
				t.Fatalf("Cache-Control = %q", got)
			}
		})
	}

	res := f.get("/home")
	body := res.Body.String()
	for _, want := range []string{
		`<html lang="de">`,
		`<title>Outline</title>`,
		`<meta name="slack-app-id" content="A1" />`,
		`<script type="module" nonce="`,
		`src="/static/assets/index.abc123.js"`,
		`<link rel="prefetch" href="/static/assets/vendor.def456.js" as="script" crossorigin="anonymous"/>`,
		`<link rel="prefetch" href="/static/assets/style.012.css" as="style" crossorigin="anonymous"/>`,
		`<link rel="manifest" href="/static/manifest.webmanifest" />`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	for _, placeholder := range []string{"{env}", "{lang}", "{title}", "{description}", "{content}", "{cdn-url}", "{head-tags}", "{slack-app-id}", "{script-tags}", "{csp-nonce}"} {
		if strings.Contains(body, placeholder) {
			t.Errorf("page has the placeholder %s", placeholder)
		}
	}

	env := pageEnv(t, body)
	if env["URL"] != "https://outline.example.com" || env["COLLABORATION_URL"] != "wss://outline.example.com" {
		t.Fatalf("URLs = %v, %v", env["URL"], env["COLLABORATION_URL"])
	}
	if env["SLACK_APP_ID"] != "A1" || env["ENVIRONMENT"] != "production" || env["APP_NAME"] != "Outline" {
		t.Fatalf("env = %v", env)
	}
	if _, ok := env["SECRET_KEY"]; ok {
		t.Fatal("secrets must not reach the page")
	}
	if _, ok := env["SENTRY_DSN"]; ok {
		t.Fatal("unset optional variables are left out")
	}
	if a, ok := env["analytics"].([]any); !ok || len(a) != 0 {
		t.Fatalf("analytics = %v", env["analytics"])
	}
}

func TestAppShellNonce(t *testing.T) {
	f := newFixture(t, map[string]string{})
	res := f.get("/")
	csp := res.Header().Get("Content-Security-Policy")
	m := regexp.MustCompile(`'nonce-([0-9a-f]{32})'`).FindStringSubmatch(csp)
	if m == nil {
		t.Fatalf("no nonce in %q", csp)
	}
	if strings.Count(res.Body.String(), `nonce="`+m[1]+`"`) < 3 {
		t.Fatal("the page's scripts should carry the policy's nonce")
	}
	other := f.get("/")
	if strings.Contains(other.Header().Get("Content-Security-Policy"), m[1]) {
		t.Fatal("each response needs a new nonce")
	}
}

func TestEnvEscapesScript(t *testing.T) {
	f := newFixture(t, map[string]string{"OIDC_LOGOUT_URI": "https://idp.example.com/</script><script>alert(1)</script>"})
	body := f.get("/").Body.String()
	if strings.Contains(body, "</script><script>alert(1)") {
		t.Fatal("window.env must not be able to close its script element")
	}
	if pageEnv(t, body)["OIDC_LOGOUT_URI"] != "https://idp.example.com/</script><script>alert(1)</script>" {
		t.Fatal("the value should survive decoding")
	}
}

func TestEnvURLFromRequest(t *testing.T) {
	f := newFixture(t, map[string]string{"URL": ""})
	env := pageEnv(t, f.get("/").Body.String())
	if env["URL"] != "http://outline.example.com" || env["COLLABORATION_URL"] != "ws://outline.example.com" {
		t.Fatalf("URLs = %v, %v", env["URL"], env["COLLABORATION_URL"])
	}

	// A configured collaboration URL is kept.
	f = newFixture(t, map[string]string{"URL": "", "COLLABORATION_URL": "https://collab.example.com"})
	env = pageEnv(t, f.get("/").Body.String())
	if env["URL"] != "http://outline.example.com" || env["COLLABORATION_URL"] != "wss://collab.example.com" {
		t.Fatalf("URLs = %v, %v", env["URL"], env["COLLABORATION_URL"])
	}
}

func TestPublicEnv(t *testing.T) {
	env := map[string]string{
		"COLLABORATION_URL":     "https://collab.example.com/",
		"SLACK_KEY":             "legacy-slack",
		"SOURCE_VERSION":        "v1",
		"OIDC_DISABLE_REDIRECT": "true",
		"CDN_URL":               "https://cdn.example.com/",
	}
	cfg := configFromLookup(auth.Config{URL: "https://outline.example.com/"}, files.Config{ImportMaxSize: 5000},
		func(k string) string { return env[k] })
	public := newServer(cfg).public
	want := map[string]any{
		"URL":                          "https://outline.example.com",
		"COLLABORATION_URL":            "wss://collab.example.com",
		"SLACK_CLIENT_ID":              "legacy-slack",
		"VERSION":                      "v1",
		"FILE_STORAGE_IMPORT_MAX_SIZE": int64(5000),
		"OIDC_DISABLE_REDIRECT":        true,
		"CDN_URL":                      "https://cdn.example.com",
		"DEFAULT_LANGUAGE":             "en_US",
		"APP_NAME":                     "Outline",
	}
	for k, v := range want {
		if public[k] != v {
			t.Errorf("%s = %#v, want %#v", k, public[k], v)
		}
	}
}

func TestEmailEnabled(t *testing.T) {
	f := newFixture(t, map[string]string{})
	if pageEnv(t, f.get("/").Body.String())["EMAIL_ENABLED"] != false {
		t.Fatal("email needs SMTP settings")
	}
	f.app.Settings().SMTP.Enabled = true
	if pageEnv(t, f.get("/").Body.String())["EMAIL_ENABLED"] != true {
		t.Fatal("EMAIL_ENABLED should follow the mailer settings")
	}
}

func TestScannerPaths(t *testing.T) {
	f := newFixture(t, map[string]string{})

	// TestScannerPattern covers the pattern; "returns 404 for the legacy SSE
	// transport probe" and socket.io's path have their own routes.
	for _, path := range []string{"/wp-login.php", "/.well-known/gpc.json", "/sse", "/realtime/"} {
		res := f.get(path)
		expectStatus(t, res, http.StatusNotFound)
		if strings.Contains(res.Body.String(), "<title>") {
			t.Errorf("%s rendered the app shell", path)
		}
	}
}

func TestRoutesTheShellLeavesAlone(t *testing.T) {
	f := newFixture(t, map[string]string{})

	// Unknown API paths keep PocketBase's JSON 404.
	res := f.do(http.MethodPost, "/api/nope", nil)
	expectStatus(t, res, http.StatusNotFound)
	if !strings.HasPrefix(res.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("Content-Type = %q", res.Header().Get("Content-Type"))
	}
	expectStatus(t, f.get("/api/nope"), http.StatusNotFound)
	expectStatus(t, f.do(http.MethodPost, "/home", nil), http.StatusNotFound)

	// Routes of other groups still answer.
	if res := f.get("/auth/redirect"); strings.Contains(res.Body.String(), "<title>") {
		t.Fatal("/auth/redirect rendered the app shell")
	}

	// API responses get no page policy.
	if csp := f.do(http.MethodPost, "/api/auth.config", nil).Header().Get("Content-Security-Policy"); csp != "" {
		t.Fatalf("API response has a policy: %q", csp)
	}
}

func TestContentSecurityPolicy(t *testing.T) {
	f := newFixture(t, map[string]string{})

	// "should only allow framing of app pages on the same origin"
	csp := f.get("/").Header().Get("Content-Security-Policy")
	for _, want := range []string{"frame-ancestors 'self'", "script-src https://outline.example.com outline.example.com/static/ 'nonce-", "base-uri 'none'", "connect-src *"} {
		if !strings.Contains(csp, want) {
			t.Errorf("policy %q lacks %q", csp, want)
		}
	}

	// "should still send a policy for responses that do not render the app"
	csp = f.get("/wp-login.php").Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src") || !strings.Contains(csp, "nonce-") {
		t.Fatalf("policy = %q", csp)
	}

	res := f.get("/robots.txt")
	if res.Header().Get("Referrer-Policy") != "no-referrer" ||
		res.Header().Get("X-DNS-Prefetch-Control") != "on" ||
		res.Header().Get("Timing-Allow-Origin") != "https://outline.example.com" {
		t.Fatalf("headers = %v", res.Header())
	}
}

// Boolean variables are read as toBoolean reads them, so "1" and "0" work.
func TestPolicyBooleans(t *testing.T) {
	env := map[string]string{
		"DEVELOPMENT_UNSAFE_INLINE_CSP": "1",
		"AWS_S3_UPLOAD_BUCKET_URL":      "https://bucket.s3.example.com",
		"AWS_S3_UPLOAD_BUCKET_NAME":     "bucket",
		"AWS_S3_FORCE_PATH_STYLE":       "0",
	}
	cfg := configFromLookup(auth.Config{URL: "https://outline.example.com"}, files.Config{},
		func(k string) string { return env[k] })
	csp := newServer(cfg).csp.header("outline.example.com", "abc", cspSources{}, false)
	if strings.Contains(csp, "'nonce-abc'") || !strings.Contains(csp, "outline.example.com/static/ 'unsafe-inline'") {
		t.Errorf("policy %q should allow inline scripts", csp)
	}
	if !strings.Contains(csp, "https://s3.example.com https://bucket.s3.example.com") {
		t.Errorf("policy %q lacks the bucket subdomain", csp)
	}
}

func TestAnalyticsScriptSources(t *testing.T) {
	f := newFixture(t, map[string]string{})
	team := testutil.Team(t, f.app, "Acme")

	// "should not allow the Google Tag Manager script source without integration"
	if csp := f.get("/").Header().Get("Content-Security-Policy"); strings.Contains(csp, "www.googletagmanager.com") {
		t.Fatalf("policy = %q", csp)
	}

	// "should allow the Google Tag Manager script source when integration is enabled"
	testutil.Save(t, f.app, "integrations", map[string]any{
		"teamId": team.Id, "type": "analytics", "service": "google-analytics",
		"settings": map[string]any{"measurementId": "G-TEST123456"},
	})

	// "should allow the instance host for self-hosted analytics integrations"
	testutil.Save(t, f.app, "integrations", map[string]any{
		"teamId": team.Id, "type": "analytics", "service": "matomo",
		"settings": map[string]any{"measurementId": "1", "instanceUrl": "https://matomo.example.com/"},
	})
	res := f.get("/")
	csp := res.Header().Get("Content-Security-Policy")
	for _, want := range []string{"www.googletagmanager.com", "www.google-analytics.com", "matomo.example.com", "nonce-"} {
		if !strings.Contains(csp, want) {
			t.Errorf("policy %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "'unsafe-inline'; script-src") {
		t.Fatal("scripts must not be unsafe-inline")
	}
	analytics := pageEnv(t, res.Body.String())["analytics"].([]any)
	if len(analytics) != 2 || analytics[0].(map[string]any)["service"] != "google-analytics" ||
		analytics[0].(map[string]any)["settings"].(map[string]any)["measurementId"] != "G-TEST123456" {
		t.Fatalf("analytics = %v", analytics)
	}
}

// From workspace.test.ts: getWorkspaceRenderOptions.
func TestPublicBranding(t *testing.T) {
	f := newFixture(t, map[string]string{})

	// "should return only analytics without a workspace"
	if body := f.get("/").Body.String(); !strings.Contains(body, "<title>Outline</title>") {
		t.Fatal("expected the default title")
	}

	team := testutil.Save(t, f.app, "teams", map[string]any{
		"name": "Acme <Docs>", "description": "Our handbook",
		"avatarUrl": "https://example.com/avatar.png",
	})

	// "should return only analytics without public branding"
	if body := f.get("/").Body.String(); strings.Contains(body, "Acme") {
		t.Fatal("the workspace name needs public branding")
	}

	// "should return the workspace name and description with public branding"
	team.Set("preferences", map[string]any{"publicBranding": true})
	if err := f.app.Save(team); err != nil {
		t.Fatal(err)
	}
	body := f.get("/").Body.String()
	for _, want := range []string{
		"<title>Acme &lt;Docs&gt;</title>",
		`<meta name="description" content="Our handbook" />`,
		`href="https://example.com/avatar.png"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %s", want)
		}
	}
}

func TestPublicBrandingAvatarAttachment(t *testing.T) {
	f := newFixture(t, map[string]string{})
	team := testutil.Team(t, f.app, "Acme")
	user := testutil.User(t, f.app, team, "a@example.com", "admin")
	attachment := testutil.Save(t, f.app, "attachments", map[string]any{
		"teamId": team.Id, "userId": user.Id, "key": "avatars/" + user.Id + "/a.png",
		"contentType": "image/png", "size": 1, "acl": "public-read",
	})
	team.Set("avatarUrl", "/api/attachments.redirect?id="+attachment.Id)
	team.Set("preferences", map[string]any{"publicBranding": true})
	if err := f.app.Save(team); err != nil {
		t.Fatal(err)
	}
	if body := f.get("/").Body.String(); !strings.Contains(body, `href="`+files.URLForKey(attachment.GetString("key"))+`"`) {
		t.Fatal("a public avatar should link to its file")
	}

	attachment.Set("acl", "private")
	if err := f.app.Save(attachment); err != nil {
		t.Fatal(err)
	}
	if body := f.get("/").Body.String(); !strings.Contains(body, `href="https://outline.example.com/api/files.get?sig=`) {
		t.Fatal("a private avatar should get a signed URL")
	}
}

// From index.test.ts: "canonical host redirects", cloud hosted.
func TestCanonicalHostRedirects(t *testing.T) {
	f := newFixture(t, map[string]string{"URL": "https://app.outline.dev", "DEPLOYMENT": "hosted"})
	testutil.Save(t, f.app, "teams", map[string]any{"name": "Acme", "subdomain": "acme", "domain": "docs.acme.com"})

	// "should redirect to the custom domain when one is set"
	res := f.do(http.MethodGet, "/doc/abc?x=1", http.Header{"Host": {"acme.outline.dev"}})
	expectStatus(t, res, http.StatusFound)
	if got := res.Header().Get("Location"); got != "https://docs.acme.com/doc/abc?x=1" {
		t.Fatalf("Location = %q", got)
	}

	// "should not redirect a request already on the canonical host"
	expectStatus(t, f.do(http.MethodGet, "/doc/abc", http.Header{"Host": {"docs.acme.com"}}), http.StatusOK)

	// A host without a workspace goes to the URL setting.
	res = f.do(http.MethodGet, "/", http.Header{"Host": {"elsewhere.example.com"}})
	expectStatus(t, res, http.StatusFound)
	if got := res.Header().Get("Location"); got != "https://app.outline.dev" {
		t.Fatalf("Location = %q", got)
	}

	// Encoded characters of the path survive the redirect.
	res = f.do(http.MethodGet, "/doc/a%2Fb", http.Header{"Host": {"acme.outline.dev"}})
	if got := res.Header().Get("Location"); got != "https://docs.acme.com/doc/a%2Fb" {
		t.Fatalf("Location = %q", got)
	}
}

// A suspended workspace's host goes to the URL setting, as a host without
// a workspace does.
func TestSuspendedWorkspaceRedirects(t *testing.T) {
	f := newFixture(t, map[string]string{"URL": "https://app.outline.dev", "DEPLOYMENT": "hosted"})
	testutil.Save(t, f.app, "teams", map[string]any{
		"name": "Acme", "subdomain": "acme", "suspendedAt": "2024-01-01 00:00:00.000Z",
		"preferences": map[string]any{"publicBranding": true},
	})
	res := f.do(http.MethodGet, "/", http.Header{"Host": {"acme.outline.dev"}})
	expectStatus(t, res, http.StatusFound)
	if got := res.Header().Get("Location"); got != "https://app.outline.dev" {
		t.Fatalf("Location = %q", got)
	}
}

func TestAnalyticsWithoutSettings(t *testing.T) {
	f := newFixture(t, map[string]string{})
	team := testutil.Team(t, f.app, "Acme")
	testutil.Save(t, f.app, "integrations", map[string]any{"teamId": team.Id, "type": "analytics", "service": "matomo"})

	res := f.get("/")
	expectStatus(t, res, http.StatusOK)
	analytics := pageEnv(t, res.Body.String())["analytics"].([]any)
	if len(analytics) != 1 || analytics[0].(map[string]any)["settings"] != nil {
		t.Fatalf("analytics = %v", analytics)
	}
}

// The build may be made after the server started.
func TestBuildAfterStart(t *testing.T) {
	root := fixtureRoot(t)
	manifest := filepath.Join(root, "build", "app", ".vite", "manifest.json")
	content, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, map[string]string{"WEB_ROOT": root})
	expectStatus(t, f.get("/"), http.StatusInternalServerError)

	if err := os.WriteFile(manifest, content, 0o644); err != nil {
		t.Fatal(err)
	}
	res := f.get("/")
	expectStatus(t, res, http.StatusOK)
	if !strings.Contains(res.Body.String(), `src="/static/assets/index.abc123.js"`) {
		t.Fatal("the page should load the entry chunk of the new build")
	}
}

func TestSelfHostedDoesNotRedirect(t *testing.T) {
	f := newFixture(t, map[string]string{})
	testutil.Save(t, f.app, "teams", map[string]any{"name": "Acme", "domain": "docs.acme.com"})
	expectStatus(t, f.do(http.MethodGet, "/", http.Header{"Host": {"other.example.com"}}), http.StatusOK)
}

func TestLocales(t *testing.T) {
	f := newFixture(t, map[string]string{})

	// "should require revalidation before reusing a cached translation"
	res := f.get("/locales/en_US.json")
	expectStatus(t, res, http.StatusOK)
	h := res.Header()
	if !strings.Contains(h.Get("Content-Type"), "application/json") || h.Get("Cache-Control") != "public, no-cache" ||
		h.Get("ETag") == "" || h.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("headers = %v", h)
	}

	// "should omit entries that match their key"
	var body map[string]string
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["Saving"]; ok || len(body) == 0 {
		t.Fatalf("en_US has %d entries, Saving: %v", len(body), ok)
	}
	for k, v := range body {
		if k == v {
			t.Fatalf("%q matches its key", k)
		}
	}

	// "should keep translated entries"
	res = f.get("/locales/de_DE.json")
	body = nil
	_ = json.Unmarshal(res.Body.Bytes(), &body)
	if body["Saving"] != "Speichert" {
		t.Fatalf("Saving = %q", body["Saving"])
	}

	// "should return 304 when the ETag matches"
	cached := f.do(http.MethodGet, "/locales/de_DE.json", http.Header{"If-None-Match": {res.Header().Get("ETag")}})
	expectStatus(t, cached, http.StatusNotModified)

	// "should return 404 for an unknown language"
	expectStatus(t, f.get("/locales/xx_XX.json"), http.StatusNotFound)
	expectStatus(t, f.get("/locales/en_US.txt"), http.StatusNotFound)
}

func TestPublicAssets(t *testing.T) {
	f := newFixture(t, map[string]string{})

	res := f.get("/images/favicon-32.png")
	expectStatus(t, res, http.StatusOK)
	if res.Header().Get("Cache-Control") != "max-age=604800" || res.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("headers = %v", res.Header())
	}
	expectStatus(t, f.get("/fonts/missing.woff2"), http.StatusNotFound)

	// "should not serve files outside the public directory"
	for _, path := range []string{
		"/images/..%2F..%2Fpackage.json",
		"/fonts/..%2F..%2F..%2Fpackage.json",
		"/email/%2e%2e%2f%2e%2e%2fpackage.json",
		"/images/..%5C..%5Cpackage.json",
	} {
		res := f.get(path)
		expectStatus(t, res, http.StatusForbidden)
		if strings.Contains(res.Body.String(), "dependencies") {
			t.Fatalf("%s served a file outside public/", path)
		}
	}

	// "should reject paths with null bytes"
	expectStatus(t, f.get("/images/logo.png%00.txt"), http.StatusBadRequest)
}

func TestStaticAssets(t *testing.T) {
	f := newFixture(t, map[string]string{})

	res := f.get("/static/assets/index.abc123.js")
	expectStatus(t, res, http.StatusOK)
	h := res.Header()
	if h.Get("Cache-Control") != "max-age=31536000,immutable" || h.Get("Service-Worker-Allowed") != "/" ||
		h.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("headers = %v", h)
	}

	if got := f.get("/static/manifest.webmanifest").Header().Get("Content-Type"); got != "application/manifest+json" {
		t.Fatalf("manifest Content-Type = %q", got)
	}

	// The service worker is not hashed and must be revalidated.
	if got := f.get("/static/sw.js").Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("sw.js Cache-Control = %q", got)
	}

	// Missing files are a 400, so CDNs keep serving older versions.
	expectStatus(t, f.get("/static/assets/old.js"), http.StatusBadRequest)
	expectStatus(t, f.get("/static/"), http.StatusBadRequest)
	expectStatus(t, f.get("/static/assets"), http.StatusBadRequest)

	// Hidden files, such as the build manifest, are not served.
	expectStatus(t, f.get("/static/.vite/manifest.json"), http.StatusBadRequest)
}

func TestDevelopmentLoadsVite(t *testing.T) {
	f := newFixture(t, map[string]string{"NODE_ENV": "development", "URL": "http://localhost:3000"})
	res := f.get("/")
	body := res.Body.String()
	if !strings.Contains(body, `src="http://localhost:3001/static/@vite/client"`) ||
		!strings.Contains(body, `src="http://localhost:3001/static/app/index.tsx"`) {
		t.Fatalf("page does not load the Vite dev server: %s", body)
	}
	if csp := res.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "http://localhost:3001") {
		t.Fatalf("policy = %q", csp)
	}

	// Vite serves /static in development.
	res = f.get("/static/assets/index.abc123.js")
	expectStatus(t, res, http.StatusOK)
	if strings.Contains(res.Body.String(), "console.log") {
		t.Fatal("/static should be the app shell in development")
	}
}

func TestDiscovery(t *testing.T) {
	f := newFixture(t, map[string]string{})

	res := f.get("/robots.txt")
	expectStatus(t, res, http.StatusOK)
	if !strings.Contains(res.Body.String(), "Disallow: /api/") || !strings.HasPrefix(res.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("robots.txt = %s", res.Body.String())
	}

	res = f.get("/opensearch.xml")
	expectStatus(t, res, http.StatusOK)
	if res.Header().Get("Cache-Control") != "public, max-age=604800" ||
		!strings.Contains(res.Body.String(), `template="http://outline.example.com/search/{searchTerms}?ref=opensearch"`) {
		t.Fatalf("opensearch.xml = %v %s", res.Header(), res.Body.String())
	}
}

func TestMissingBuild(t *testing.T) {
	f := newFixture(t, map[string]string{"WEB_ROOT": t.TempDir()})
	expectStatus(t, f.get("/"), http.StatusInternalServerError)
}

func TestScannerPattern(t *testing.T) {
	// From server/utils/url.test.ts: isInvalidAppPath.
	for _, path := range []string{
		"/.well-known/gpc.json", "/.env", "/.env.production", "/.git/config",
		"/.DS_Store", "/cgi-bin/test.cgi", "/wp-admin/setup-config.php",
		"/wp-login.php", "/wp-content/plugins/foo", "/xmlrpc.php", "/admin.php",
		"/phpmyadmin/index.php", "/actuator/health", "/HNAP1/", "/index.php",
	} {
		if !scannerPath.MatchString(path) {
			t.Errorf("%s should be a scanner path", path)
		}
	}
	for _, path := range []string{
		"/", "/home", "/doc/document-slug", "/collection/abc123",
		"/settings/account", "/api/documents.list",
	} {
		if scannerPath.MatchString(path) {
			t.Errorf("%s should be a legitimate path", path)
		}
	}
}
