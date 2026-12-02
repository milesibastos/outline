package links

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func setup(t *testing.T) (*testutil.Client, http.Handler) {
	t.Helper()
	app := testutil.App(t)
	deps := service.Deps{}.WithDefaults(app)
	deps.Auth.URL = "https://app.outline.test"
	Register(app, deps)
	handler := testutil.Handler(t, app)
	user := testutil.User(t, app, testutil.Team(t, app, "Acme"), "user@acme.test", "member")

	// The resolver of urls.test.ts: valid.custom.domain is a CNAME of the
	// server's domain, and other hosts have no CNAME (Go answers the host).
	lookup := lookupCNAME
	lookupCNAME = func(_ context.Context, host string) (string, error) {
		if strings.Contains(host, "valid.custom.domain") {
			return "secure.outline.test.", nil
		}
		return host + ".", nil
	}
	t.Cleanup(func() { lookupCNAME = lookup })
	return testutil.NewClient(t, app, handler, user), handler
}

func TestCheckEmbed(t *testing.T) {
	user, handler := setup(t)
	// should fail with status 400 bad request when url is missing
	user.Post("/api/urls.checkEmbed", nil).Expect(t, http.StatusBadRequest)
	// should fail with status 400 bad request when url is not a valid URL
	user.Post("/api/urls.checkEmbed", map[string]any{"url": "not-a-url"}).Expect(t, http.StatusBadRequest)
	user.Post("/api/urls.checkEmbed", map[string]any{"url": "javascript:alert(1)"}).Expect(t, http.StatusBadRequest)
	testutil.Anonymous(t, handler).Post("/api/urls.checkEmbed", map[string]any{"url": "https://example.com"}).Expect(t, http.StatusUnauthorized)

	// should return a result for valid URLs: a known embed needs no request.
	res := user.Post("/api/urls.checkEmbed", map[string]any{"url": "https://www.youtube.com/watch?v=dQw4w9WgXcQ"}).Expect(t, http.StatusOK)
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
	user, _ := setup(t)
	// should succeed with custom domain pointing at server
	user.Post("/api/urls.validateCustomDomain", map[string]any{"hostname": "valid.custom.domain"}).Expect(t, http.StatusOK)
	// should fail with another domain
	user.Post("/api/urls.validateCustomDomain", map[string]any{"hostname": "google.com"}).Expect(t, http.StatusBadRequest)
	user.Post("/api/urls.validateCustomDomain", nil).Expect(t, http.StatusBadRequest)
}

func TestValidateCustomDomainInUse(t *testing.T) {
	app := testutil.App(t)
	deps := service.Deps{}.WithDefaults(app)
	Register(app, deps)
	team := testutil.Team(t, app, "Acme")
	testutil.Set(t, app, team, "domain", "docs.acme.test")
	user := testutil.NewClient(t, app, testutil.Handler(t, app), testutil.User(t, app, team, "user@acme.test", "member"))
	user.Post("/api/urls.validateCustomDomain", map[string]any{"hostname": "https://Docs.acme.test/home"}).
		ExpectError(t, http.StatusBadRequest, "Domain is already in use")
}

// The cases of shared/editor/embeds/index.test.ts.
func TestEmbedRegexes(t *testing.T) {
	match := func(id, url string) bool {
		i := slices.IndexFunc(embeds, func(e embed) bool { return e.id == id })
		if i < 0 {
			t.Fatalf("embed %s not found", id)
		}
		return embeds[i].match(url)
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
	for _, c := range []struct {
		header, value, reason string
	}{
		{"", "", ""},
		{"X-Frame-Options", "SAMEORIGIN", "x-frame-options"},
		{"Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'", "csp-frame-ancestors"},
		{"Content-Security-Policy", "frame-ancestors *", ""},
		{"Content-Security-Policy", "frame-ancestors https://example.com", "csp-frame-ancestors"},
		{"Cross-Origin-Embedder-Policy", "require-corp", "coep"},
		{"Cross-Origin-Embedder-Policy", "unsafe-none", ""},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if c.header != "" {
				w.Header().Set(c.header, c.value)
			}
		}))
		client := httpClient
		// The test server is on loopback, which the fetch client refuses.
		httpClient = srv.Client()
		got := checkEmbeddability(context.Background(), srv.URL)
		httpClient = client
		srv.Close()
		if got.Reason != c.reason || got.Embeddable != (c.reason == "") {
			t.Errorf("%s: %s: got %+v", c.header, c.value, got)
		}
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	client := httpClient
	defer func() { httpClient = client }()
	httpClient = srv.Client()
	if got := checkEmbeddability(context.Background(), srv.URL); got.Reason != "http-error" {
		t.Fatalf("expected an http error, got %+v", got)
	}
}
