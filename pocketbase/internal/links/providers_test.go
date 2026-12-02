package links

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// fakeProvider unfurls the URLs it has an answer for, and counts calls.
// during, when set, runs while a URL is unfurled.
type fakeProvider struct {
	answers map[string]Unfurl
	errs    map[string]error
	calls   int
	during  func(url string)
}

func (f *fakeProvider) provider(name string) *UnfurlProvider {
	return &UnfurlProvider{
		Name: name,
		Unfurl: func(_ context.Context, _ core.App, url string, actor *policy.Actor) (Unfurl, error) {
			f.calls++
			if f.during != nil {
				f.during(url)
			}
			return f.answers[url], f.errs[url]
		},
		CacheExpiry: time.Minute,
	}
}

func TestUnfurlProviders(t *testing.T) {
	app := testutil.App(t)
	deps := service.Deps{Content: &content.Stub{}}.WithDefaults(app)
	deps.Auth.URL = baseURL
	first := &fakeProvider{
		answers: map[string]Unfurl{"https://git.test/acme/issues/1": {"type": present.UnfurlTypeIssue, "id": "1", "title": "Bug", "labels": []any{}}},
		errs: map[string]error{
			"https://git.test/private": &UnfurlError{Message: "Not found"},
			"https://git.test/broken":  errors.New("database is down"),
		},
	}
	last := &fakeProvider{answers: map[string]Unfurl{
		"https://git.test/acme/issues/1": {"type": present.UnfurlTypeURL, "title": "Never used"},
		"https://example.com":            {"type": present.UnfurlTypeURL, "url": "https://example.com", "title": "Example", "secret": "kept out"},
	}}

	// The fallback goes last, whatever its place; nil providers are off.
	fallback := last.provider("last")
	fallback.Fallback = true
	Register(app, deps, files.Config{SecretKey: "secret"}, fallback, nil, first.provider("first"))
	handler := testutil.Handler(t, app)
	team := testutil.Team(t, app, "Acme")
	member := testutil.User(t, app, team, "user@acme.test", "member")
	user := testutil.NewClient(t, app, handler, member)
	post := func(url string, status int) map[string]any {
		t.Helper()
		return user.Post("/api/urls.unfurl", map[string]any{"url": url}).Expect(t, status).JSON
	}

	// The first provider that knows a URL unfurls it, as the plugin made it.
	issue := post("https://git.test/acme/issues/1", http.StatusOK)
	if issue["type"] != present.UnfurlTypeIssue || issue["title"] != "Bug" || issue["labels"] == nil {
		t.Errorf("issue unfurl = %v", issue)
	}

	// A URL keeps only the fields of a URL unfurl.
	page := post("https://example.com", http.StatusOK)
	if page["title"] != "Example" || page["secret"] != nil {
		t.Errorf("url unfurl = %v", page)
	}

	// Unfurls and their errors are cached for the user.
	post("https://git.test/private", http.StatusNoContent)
	calls := first.calls
	post("https://git.test/acme/issues/1", http.StatusOK)
	post("https://git.test/private", http.StatusNoContent)
	if first.calls != calls {
		t.Errorf("cached unfurls called the provider again")
	}

	// Responses do not change the cached unfurl, which requests share.
	if cached := first.answers["https://git.test/acme/issues/1"]; cached["ok"] != nil || cached["status"] != nil {
		t.Errorf("the response changed the cached unfurl: %v", cached)
	}

	// A URL no provider knows is not cached.
	post("https://nobody.test", http.StatusNoContent)
	post("https://nobody.test", http.StatusNoContent)
	if first.calls != calls+2 {
		t.Errorf("calls = %d, want %d", first.calls, calls+2)
	}

	// Other errors fail the request.
	user.Post("/api/urls.unfurl", map[string]any{"url": "https://git.test/broken"}).Expect(t, http.StatusInternalServerError)

	// Connecting or removing an embed integration clears the team's
	// unfurls, so the providers are asked again.
	integration := testutil.Save(t, app, "integrations", map[string]any{
		"teamId": team.Id, "userId": member.Id, "service": "github", "type": "embed",
	})
	calls = first.calls
	post("https://git.test/acme/issues/1", http.StatusOK)
	testutil.Set(t, app, integration, "deletedAt", time.Now().UTC().Format(time.RFC3339))
	post("https://git.test/acme/issues/1", http.StatusOK)
	if first.calls != calls+2 {
		t.Errorf("calls = %d, want %d: integration changes did not clear the unfurls", first.calls, calls+2)
	}

	// An unfurl made while the team's unfurls are cleared is not cached.
	first.answers["https://git.test/racing"] = Unfurl{"type": present.UnfurlTypeIssue, "title": "Racing"}
	first.during = func(url string) {
		if url == "https://git.test/racing" {
			testutil.Save(t, app, "integrations", map[string]any{
				"teamId": team.Id, "userId": member.Id, "service": "github", "type": "embed",
			})
		}
	}
	calls = first.calls
	post("https://git.test/racing", http.StatusOK)
	first.during = nil
	post("https://git.test/racing", http.StatusOK)
	if first.calls != calls+2 {
		t.Errorf("calls = %d, want %d: an unfurl made during a clear was cached", first.calls, calls+2)
	}
}
