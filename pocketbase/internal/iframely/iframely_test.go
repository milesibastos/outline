package iframely

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// fakeIframely answers every request with body and records the requested
// URLs.
type fakeIframely struct {
	body     string
	requests []string
}

func (f *fakeIframely) RoundTrip(req *http.Request) (*http.Response, error) {
	f.requests = append(f.requests, req.URL.String())
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(f.body)), Header: http.Header{}}, nil
}

func config(fake http.RoundTripper) Config {
	return Config{APIKey: "key", CDNURL: "https://cdn.test", Client: &http.Client{Transport: fake}}
}

const flickr = `{
	"url": "https://www.flickr.com",
	"type": "rich",
	"meta": {
		"title": "Flickr",
		"description": "The safest and most inclusive global community of photography enthusiasts. The best place for inspiration, connection, and sharing!"
	},
	"links": {
		"thumbnail": [{"href": "https://combo.staticflickr.com/66a031f9fc343c5e42d965ca/671aaf5d51c929e483e8b26d_Open%20Graph%20Home.jpg", "type": "image/jpg", "media": {"width": 1200, "height": 630}}],
		"icon": [{"href": "https://combo.staticflickr.com/66a031f9fc343c5e42d965ca/67167dd041b0982f0f230dab_flickr-webclip.png"}]
	}
}`

// Mirrors plugins/iframely/server/iframely.test.ts, which runs through
// urls.unfurl.
func TestUnfurl(t *testing.T) {
	app := testutil.App(t)
	deps := service.Deps{Content: &content.Stub{}}.WithDefaults(app)
	fake := &fakeIframely{body: flickr}
	links.Register(app, deps, files.Config{SecretKey: "secret"}, Provider(config(fake)))
	handler := testutil.Handler(t, app)
	team := testutil.Team(t, app, "Acme")
	user := testutil.NewClient(t, app, handler, testutil.User(t, app, team, "user@acme.test", "member"))

	// should succeed with status 200 ok for a valid external url
	body := user.Post("/api/urls.unfurl", map[string]any{"url": "https://www.flickr.com"}).Expect(t, http.StatusOK).JSON
	want := map[string]any{
		"type":         "url",
		"url":          "https://www.flickr.com",
		"title":        "Flickr",
		"description":  "The safest and most inclusive global community of photography enthusiasts. The best place for inspiration, connection, and sharing!",
		"thumbnailUrl": "https://combo.staticflickr.com/66a031f9fc343c5e42d965ca/671aaf5d51c929e483e8b26d_Open%20Graph%20Home.jpg",
		"faviconUrl":   "https://combo.staticflickr.com/66a031f9fc343c5e42d965ca/67167dd041b0982f0f230dab_flickr-webclip.png",
	}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("%s = %v, want %v", k, body[k], v)
		}
	}
	if got, want := fake.requests[0], "https://iframe.ly/api/iframely?url=https%3A%2F%2Fwww.flickr.com&api_key=key"; got != want {
		t.Errorf("requested %s, want %s", got, want)
	}

	// An unfurl is cached for the user.
	user.Post("/api/urls.unfurl", map[string]any{"url": "https://www.flickr.com"}).Expect(t, http.StatusOK)
	if len(fake.requests) != 1 {
		t.Errorf("requests = %d, want the cached unfurl", len(fake.requests))
	}

	// should succeed with status 204 no content for a non-existing external url
	fake.body = `{"status": 404, "error": "Iframely could not fetch the given URL. The content is no longer available at the origin."}`
	user.Post("/api/urls.unfurl", map[string]any{"url": "https://random.url"}).Expect(t, http.StatusNoContent)

	// should not unfurl external urls for guests
	guest := testutil.NewClient(t, app, handler, testutil.User(t, app, team, "guest@acme.test", "guest"))
	calls := len(fake.requests)
	guest.Post("/api/urls.unfurl", map[string]any{"url": "https://github.com/acme/private/issues/1"}).Expect(t, http.StatusNoContent)
	if len(fake.requests) != calls {
		t.Error("a guest's unfurl requested Iframely")
	}
}

// The cache expiry of errors: should cache a permanent external url error
// for a day, and a transient one for a minute.
func TestUnfurlErrors(t *testing.T) {
	app := testutil.App(t)
	for _, tc := range []struct {
		body   string
		expiry time.Duration
	}{
		{`{"status": 403, "error": "Iframely could not fetch the given URL."}`, 24 * time.Hour},
		{`{"status": 404, "error": "Not found"}`, 24 * time.Hour},
		{`{"status": 418, "error": "Iframely timed out fetching the given URL."}`, 0},
		{`{"status": 429, "error": "Too many requests"}`, 0},
		{`{"status": 500, "error": "Server error"}`, 0},
		{`{"error": "no status"}`, 0},
	} {
		unfurl, err := Provider(config(&fakeIframely{body: tc.body})).Unfurl(context.Background(), app, "https://example.com", nil)
		var unfurlErr *links.UnfurlError
		if unfurl != nil || !errors.As(err, &unfurlErr) || unfurlErr.CacheExpiry != tc.expiry {
			t.Errorf("%s: unfurl %v, error %v, want an UnfurlError cached for %v", tc.body, unfurl, err, tc.expiry)
		}
	}

	// A request that fails is an error too.
	if _, err := Provider(config(&fakeIframely{body: "not json"})).Unfurl(context.Background(), app, "https://example.com", nil); err == nil {
		t.Error("a failed request unfurled")
	}

	// The error of a request that fails, which is logged, leaves out the
	// API key.
	cfg := config(failingTransport{})
	cfg.APIKey = "s3cret"
	_, err := Provider(cfg).Unfurl(context.Background(), app, "https://example.com", nil)
	var unfurlErr *links.UnfurlError
	if !errors.As(err, &unfurlErr) || strings.Contains(unfurlErr.Message, "s3cret") || unfurlErr.CacheExpiry != 0 {
		t.Errorf("error %v, want an UnfurlError without the API key", err)
	}
}

// failingTransport fails every request.
type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection refused")
}

func TestConfig(t *testing.T) {
	for _, tc := range []struct {
		cfg     Config
		enabled bool
	}{
		{Config{}, false},
		{Config{APIKey: "key"}, true},
		{Config{URL: DefaultURL}, false},
		{Config{URL: DefaultURL + "/"}, false},
		{Config{URL: DefaultURL + "/", APIKey: "key"}, true},
		{Config{URL: "https://iframely.internal"}, true},
		{Config{URL: "iframely.internal"}, false},
	} {
		if got := tc.cfg.Enabled(); got != tc.enabled {
			t.Errorf("%+v: enabled %v, want %v", tc.cfg, got, tc.enabled)
		}
	}

	// A self-hosted Iframely has no /api path; a Figma link shows the
	// app's Figma icon.
	fake := &fakeIframely{body: `{"url": "https://figma.com/file/1", "meta": {"title": "Design", "site": "Figma"}, "links": {}}`}
	cfg := Config{URL: "https://iframely.internal", CDNURL: "https://cdn.test", Client: &http.Client{Transport: fake}}
	unfurl, err := Provider(cfg).Unfurl(context.Background(), testutil.App(t), "https://figma.com/file/1", nil)
	if err != nil || unfurl["faviconUrl"] != "https://cdn.test/images/figma.png" || unfurl["thumbnailUrl"] != "" {
		t.Errorf("unfurl %v, %v", unfurl, err)
	}
	if !strings.HasPrefix(fake.requests[0], "https://iframely.internal/iframely?") {
		t.Errorf("requested %s", fake.requests[0])
	}

	// The cloud service with a trailing slash still has the /api path.
	fake = &fakeIframely{body: flickr}
	cfg = Config{URL: DefaultURL + "/", APIKey: "key", Client: &http.Client{Transport: fake}}
	if _, err := Provider(cfg).Unfurl(context.Background(), testutil.App(t), "https://www.flickr.com", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(fake.requests[0], DefaultURL+"/api/iframely?") {
		t.Errorf("requested %s", fake.requests[0])
	}

	// Ungrouped links have no thumbnail or icon, but the page unfurls.
	fake = &fakeIframely{body: `{"url": "https://example.com", "meta": {"title": "Example"}, "links": [{"href": "https://example.com/a.png", "rel": ["thumbnail"]}]}`}
	cfg = Config{URL: "https://iframely.internal", Client: &http.Client{Transport: fake}}
	unfurl, err = Provider(cfg).Unfurl(context.Background(), testutil.App(t), "https://example.com", nil)
	if err != nil || unfurl["title"] != "Example" || unfurl["thumbnailUrl"] != "" {
		t.Errorf("ungrouped links: unfurl %v, %v", unfurl, err)
	}
}
