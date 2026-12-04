package links

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/cache"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

type fixture struct {
	app     core.App
	handler http.Handler
	team    *core.Record
	member  *core.Record
	user    *testutil.Client

	// lookups are the names the test resolver was asked for.
	lookups []string
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	deps := service.Deps{Content: &content.Stub{}}.WithDefaults(app)
	deps.Auth.URL = "https://app.outline.test"
	Register(app, deps, files.Config{SecretKey: "secret", URL: "http://localhost"})
	f := &fixture{app: app, handler: testutil.Handler(t, app), team: testutil.Team(t, app, "Acme")}
	f.member = testutil.User(t, app, f.team, "user@acme.test", "member")
	f.user = testutil.NewClient(t, app, f.handler, f.member)

	// The resolver of urls.test.ts: valid.custom.domain is a CNAME of the
	// server's domain, and other hosts have no CNAME (Go answers the host).
	lookup := lookupCNAME
	lookupCNAME = func(_ context.Context, host string) (string, error) {
		f.lookups = append(f.lookups, host)
		if strings.Contains(host, "valid.custom.domain") {
			return "secure.outline.test.", nil
		}
		return strings.TrimSuffix(host, ".") + ".", nil
	}
	t.Cleanup(func() { lookupCNAME = lookup })
	return f
}

func TestCheckEmbed(t *testing.T) {
	f := setup(t)
	user := f.user

	// should fail with status 400 bad request when url is missing
	user.Post("/api/urls.checkEmbed", nil).Expect(t, http.StatusBadRequest)

	// should fail with status 400 bad request when url is not a valid URL
	user.Post("/api/urls.checkEmbed", map[string]any{"url": "not-a-url"}).Expect(t, http.StatusBadRequest)
	user.Post("/api/urls.checkEmbed", map[string]any{"url": "javascript:alert(1)"}).Expect(t, http.StatusBadRequest)
	testutil.Anonymous(t, f.handler).Post("/api/urls.checkEmbed", map[string]any{"url": "https://example.com"}).Expect(t, http.StatusUnauthorized)

	// should return a result for valid URLs: a known embed needs no request.
	res := user.Post("/api/urls.checkEmbed", map[string]any{"url": "https://www.youtube.com/watch?v=dQw4w9WgXcQ"}).Expect(t, http.StatusOK)
	if res.JSON["embeddable"] != true {
		t.Fatalf("unexpected result %v", res.JSON)
	}

	// z.url() trims the url, so surrounding spaces are no error.
	res = user.Post("/api/urls.checkEmbed", map[string]any{"url": " https://www.youtube.com/watch?v=dQw4w9WgXcQ "}).Expect(t, http.StatusOK)
	if res.JSON["embeddable"] != true {
		t.Fatalf("unexpected result %v", res.JSON)
	}

	// A URL no embed matches.
	res = user.Post("/api/urls.checkEmbed", map[string]any{"url": "ftp://example.com/file"}).Expect(t, http.StatusOK)
	if res.JSON["embeddable"] != false || res.JSON["reason"] != "no-match" {
		t.Fatalf("unexpected result %v", res.JSON)
	}
}

func TestValidateCustomDomain(t *testing.T) {
	f := setup(t)
	user := f.user

	// should succeed with custom domain pointing at server
	user.Post("/api/urls.validateCustomDomain", map[string]any{"hostname": "valid.custom.domain"}).Expect(t, http.StatusOK)

	// should fail with another domain
	user.Post("/api/urls.validateCustomDomain", map[string]any{"hostname": "google.com"}).Expect(t, http.StatusBadRequest)
	user.Post("/api/urls.validateCustomDomain", nil).Expect(t, http.StatusBadRequest)

	// Names are looked up rooted, so the resolver's search domains are not
	// tried before them.
	if !slices.Equal(f.lookups, []string{"valid.custom.domain.", "google.com."}) {
		t.Fatalf("unexpected lookups %q", f.lookups)
	}
}

func TestValidateCustomDomainInUse(t *testing.T) {
	f := setup(t)
	testutil.Set(t, f.app, f.team, "domain", "docs.acme.test")
	f.user.Post("/api/urls.validateCustomDomain", map[string]any{"hostname": "https://Docs.acme.test/home"}).
		ExpectError(t, http.StatusBadRequest, "Domain is already in use")
}

// The cases of shared/editor/embeds/index.test.ts.
func TestEmbedRegexes(t *testing.T) {
	match := func(id, url string) bool {
		list := embeds()
		i := slices.IndexFunc(list, func(e embed) bool { return e.id == id })
		if i < 0 {
			t.Fatalf("embed %s not found", id)
		}
		return list[i].match(url)
	}
	for _, c := range []struct {
		id, url string
		want    bool
	}{
		{"invision", "https://invis.io/R8ABCDEF", true},
		{"invision", "https://projects.invisionapp.com/share/ABC123", true},
		{"invision", "https://evil.example/projects.invisionapp.com/share/x", false},
		{"vimeo", "https://vimeo.com/123456789/abcdef1234", true},
		{"vimeo", "https://evil.example/?u=https://vimeo.com/123", false},
		{"youtube", "https://www.youtube.com/watch?v=dQw4w9WgXcQ", true},
		{"youtube", "https://youtu.be/dQw4w9WgXcQ", true},
		{"youtube", "https://m.youtube.com/watch?v=dQw4w9WgXcQ", true},
		{"youtube", "https://www.youtube.com/shorts/dQw4w9WgXcQ", true},
		{"youtube", "https://www.youtube-nocookie.com/embed/dQw4w9WgXcQ", true},
		{"youtube", "https://blog.example.com/youtube/how-to-film", false},
		{"youtube", "https://youtube.evil.example/watch?v=dQw4w9WgXcQ", false},
		{"plant-uml", "https://editor.plantuml.com/uml/SoWkIImgAStDuNBAJrBGjLDmpCbCJbMmKiX8pSd9vt98pKi1IW80", true},
		{"plant-uml", "https://evil.example/editor.plantuml.com/uml/abc", false},

		// The regexes whose lookaheads are checks in Go.
		{"github-gist", "https://gist.github.com/some-user/abc123", true},
		{"github-gist", "https://gist.github.com/some--user/abc123", false},
		{"github-gist", "https://gist.github.com/" + strings.Repeat("a", 40) + "/abc", false},
		{"diagrams", "https://viewer.diagrams.net/?lightbox=1#R7Vc", true},
		{"diagrams", "https://viewer.diagrams.net/proxy?url=x", false},
		{"pinterest", "https://www.pinterest.com/someone/board/", true},
		{"pinterest", "https://www.pinterest.com/someone", true},
		{"pinterest", "https://www.pinterest.com/pin/12345/", false},
	} {
		if got := match(c.id, c.url); got != c.want {
			t.Errorf("%s %s: got %v", c.id, c.url, got)
		}
	}
	if got := matchingEmbed("https://example.com/page"); got != "embed" {
		t.Fatalf("expected the generic embed, got %q", got)
	}
}

func TestCheckEmbeddabilityHeaders(t *testing.T) {
	// The test server is on loopback, which the client must be told to allow.
	client := httpClient
	httpClient = fetch.NewClient(fetch.Options{Timeout: time.Second, AllowIPAddressList: []string{"127.0.0.0/8"}})
	t.Cleanup(func() { httpClient = client })

	for _, c := range []struct {
		status        int
		header, value string
		reason        string
	}{
		{http.StatusOK, "", "", ""},
		{http.StatusOK, "X-Frame-Options", "SAMEORIGIN", "x-frame-options"},
		{http.StatusOK, "Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'", "csp-frame-ancestors"},
		{http.StatusOK, "Content-Security-Policy", "frame-ancestors *", ""},
		{http.StatusOK, "Content-Security-Policy", "frame-ancestors https://example.com", "csp-frame-ancestors"},
		{http.StatusOK, "Cross-Origin-Embedder-Policy", "require-corp", "coep"},
		{http.StatusOK, "Cross-Origin-Embedder-Policy", "unsafe-none", ""},
		{http.StatusNotFound, "", "", "http-error"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if c.header != "" {
				w.Header().Set(c.header, c.value)
			}
			w.WriteHeader(c.status)
		}))
		got := fetchCheck(context.Background(), srv.URL)
		srv.Close()
		if got.Reason != c.reason || got.Embeddable != (c.reason == "") {
			t.Errorf("%d %s: %s: got %+v", c.status, c.header, c.value, got)
		}
	}

	// Repeated COEP headers are read together, as Headers.get joins them.
	coep := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Cross-Origin-Embedder-Policy", "unsafe-none")
		w.Header().Add("Cross-Origin-Embedder-Policy", "require-corp")
	}))
	got := fetchCheck(context.Background(), coep.URL)
	coep.Close()
	if got != (embedCheck{Reason: "coep"}) {
		t.Errorf("repeated COEP headers: got %+v", got)
	}

	// Without the allowance, a private address is refused, which counts as
	// a timeout.
	httpClient = fetch.NewClient(fetch.Options{Timeout: time.Second, AllowIPAddressList: []string{}})
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	if got := fetchCheck(context.Background(), srv.URL); got != (embedCheck{Embeddable: true, Reason: "timeout"}) {
		t.Fatalf("expected the loopback address refused, got %+v", got)
	}
}

func TestCachedFetchCheck(t *testing.T) {
	client := httpClient
	httpClient = fetch.NewClient(fetch.Options{Timeout: time.Second, AllowIPAddressList: []string{"127.0.0.0/8"}})
	t.Cleanup(func() { httpClient = client })
	t.Cleanup(func() { cache.Default.Clear("embed:") })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
	}))
	defer srv.Close()

	// The request that starts the check has gone: the stored result is still
	// the page's, not a timeout.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	url := srv.URL + "/" + strings.Repeat("a", 1024)
	want := embedCheck{Reason: "x-frame-options"}
	if got := cachedFetchCheck(ctx, url); got != want {
		t.Fatalf("canceled request: got %+v", got)
	}
	if got := cachedFetchCheck(context.Background(), url); got != want {
		t.Fatalf("cached: got %+v", got)
	}

	// The key holds a hash of the url, not the url.
	if _, ok := cache.Default.Get("embed:" + url); ok {
		t.Fatal("the url is the cache key")
	}
}
