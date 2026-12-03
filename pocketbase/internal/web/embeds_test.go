package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestEmbedScriptSources ports the embed cases of the content security
// policy tests in server/routes/index.test.ts.
func TestEmbedScriptSources(t *testing.T) {
	f := newFixture(t, map[string]string{"DROPBOX_APP_KEY": "dbkey"})
	for _, tc := range []struct{ path, url, source, body string }{
		{"gitlab", "https://gitlab.com/gitlab-org/gitlab/-/snippets/1", "gitlab.com", `src="https://gitlab.com/gitlab-org/gitlab/-/snippets/1.js"`},
		{"github", "https://gist.github.com/user/abc123", "gist.github.com", `src="https://gist.github.com/abc123.js"`},
		{"dropbox", "https://www.dropbox.com/s/abc123/file.pdf", "www.dropbox.com", `data-app-key="dbkey"`},
		{"pinterest", "https://pinterest.com/user", "assets.pinterest.com", `data-pin-do="embedUser"`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			res := f.get("/embeds/" + tc.path + "?url=" + url.QueryEscape(tc.url))
			expectStatus(t, res, http.StatusOK)
			csp := res.Header().Get("Content-Security-Policy")
			_, nonce, found := strings.Cut(csp, "'nonce-")
			nonce, _, closed := strings.Cut(nonce, "'")
			if !strings.Contains(csp, tc.source) || !found || !closed {
				t.Fatalf("policy %q should allow %s with a nonce", csp, tc.source)
			}
			if got := res.Header().Get("X-Frame-Options"); got != "sameorigin" {
				t.Errorf("X-Frame-Options = %q", got)
			}
			body := res.Body.String()
			for _, want := range []string{tc.body, `<base target="_parent">`, `<script nonce="` + nonce + `">`, "frame-resized"} {
				if !strings.Contains(body, want) {
					t.Errorf("page lacks %s", want)
				}
			}
		})
	}
}

func TestEmbedStyleSources(t *testing.T) {
	f := newFixture(t, map[string]string{})
	res := f.get("/embeds/github?url=" + url.QueryEscape("https://gist.github.com/user/abc123"))
	if csp := res.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "style-src 'self' 'unsafe-inline' github.githubassets.com;") {
		t.Errorf("policy %q should allow the gist styles", csp)
	}
}

func TestEmbedPinterestBoard(t *testing.T) {
	f := newFixture(t, map[string]string{})
	res := f.get("/embeds/pinterest?url=" + url.QueryEscape("https://www.pinterest.com/user/board"))
	expectStatus(t, res, http.StatusOK)
	if body := res.Body.String(); !strings.Contains(body, `data-pin-do="embedBoard"`) || !strings.HasSuffix(body, "</html>") {
		t.Errorf("unexpected page %s", body)
	}
}

func TestEmbedEscapesTheURL(t *testing.T) {
	f := newFixture(t, map[string]string{})
	res := f.get("/embeds/gitlab?url=" + url.QueryEscape(`https://gitlab.com/a"><script>alert(1)</script>`))
	expectStatus(t, res, http.StatusOK)
	if body := res.Body.String(); strings.Contains(body, "<script>alert(1)") || !strings.Contains(body, "&quot;&gt;&lt;script&gt;") {
		t.Errorf("the url should be escaped: %s", body)
	}
}

func TestEmbedInvalidURL(t *testing.T) {
	f := newFixture(t, map[string]string{})
	for query, msg := range map[string]string{
		"":                 "Invalid URL provided",
		"?url=":            "url is required",
		"?url=nope":        "Invalid URL provided",
		"?url=https%3A%2F": "Invalid URL provided",
	} {
		res := f.get("/embeds/gitlab" + query)
		expectStatus(t, res, http.StatusBadRequest)
		if !strings.Contains(res.Body.String(), msg) {
			t.Errorf("%q: body %s lacks %q", query, res.Body.String(), msg)
		}
	}
}

// The url is parsed as Node's URL parses it: the whitespace around it is
// ignored.
func TestEmbedTrimsTheURL(t *testing.T) {
	f := newFixture(t, map[string]string{})
	res := f.get("/embeds/gitlab?url=" + url.QueryEscape(" https://gitlab.com/x\n"))
	expectStatus(t, res, http.StatusOK)
	if !strings.Contains(res.Body.String(), "frame-resized") {
		t.Errorf("unexpected page %s", res.Body.String())
	}
}

// A url of another provider, or not over https, is not embedded: the
// request falls through to the app. So does a url without a host that Node's
// URL accepts, and a host that only Unicode case folding turns into the
// provider's.
func TestEmbedOtherProviders(t *testing.T) {
	f := newFixture(t, map[string]string{})
	for _, path := range []string{
		"/embeds/gitlab?url=" + url.QueryEscape("https://gist.github.com/user/abc123"),
		"/embeds/github?url=" + url.QueryEscape("http://gist.github.com/user/abc123"),
		"/embeds/dropbox?url=" + url.QueryEscape("https://dropbox.com.evil.test/s/x"),
		"/embeds/gitlab?url=" + url.QueryEscape("file:///etc/passwd"),
		"/embeds/gitlab?url=" + url.QueryEscape("https://GİTLAB.com/x"),
	} {
		res := f.get(path)
		if strings.Contains(res.Body.String(), "frame-resized") {
			t.Errorf("%s should not render an embed", path)
		}
		if !strings.Contains(res.Body.String(), "window.env") {
			t.Errorf("%s should render the app", path)
		}
	}
}
