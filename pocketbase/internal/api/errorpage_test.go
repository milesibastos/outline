package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

func TestPrefersHTML(t *testing.T) {
	for accept, want := range map[string]bool{
		"": false,
		"text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8": true, // a browser
		"*/*":                          false,
		"application/json":             false,
		"text/html":                    true,
		"text/*":                       true,
		"text/html, application/json":  true,
		"application/json, text/html":  false,
		"text/html;q=0.5, */*":         false,
		"text/html;q=0, */*":           false,
		"image/png":                    false,
		"application/json;q=0, text/*": true,
	} {
		if got := prefersHTML(accept); got != want {
			t.Errorf("prefersHTML(%q) = %v, want %v", accept, got, want)
		}
	}
}

func TestErrorHTML(t *testing.T) {
	page := errorHTML(&Error{Status: 404, ID: "not_found", Message: `<b>"Missing"</b>`})
	if !strings.Contains(page, "<title>Error - 404</title>") || !strings.Contains(page, "&lt;b&gt;&#34;Missing&#34;&lt;/b&gt;") || strings.Contains(page, "//inject-") {
		t.Fatalf("unexpected page %s", page)
	}
}

// The envelope answers a browser with the error page, as onerror does for
// a request that accepts html before json.
func TestEnvelopeErrorPage(t *testing.T) {
	for accept, html := range map[string]bool{"text/html,*/*;q=0.8": true, "": false, "*/*": false} {
		r := httptest.NewRequest(http.MethodGet, "/api/attachments.redirect", nil)
		r.Header.Set("Accept", accept)
		w := serve(r, Envelope(), func(*core.RequestEvent) error { return NotFoundError() })
		got := strings.HasPrefix(w.Header().Get("Content-Type"), "text/html")
		if w.Code != http.StatusNotFound || got != html || (html && !strings.Contains(w.Body.String(), "<h1>404</h1>")) {
			t.Errorf("Accept %q: got %d %s %s", accept, w.Code, w.Header().Get("Content-Type"), w.Body)
		}
	}
}
