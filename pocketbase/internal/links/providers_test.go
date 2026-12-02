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
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// fakeProvider unfurls the URLs it has an answer for, and counts calls.
type fakeProvider struct {
	answers map[string]Unfurl
	errs    map[string]error
	calls   int
}

func (f *fakeProvider) provider(name string) *UnfurlProvider {
	return &UnfurlProvider{
		Name: name,
		Unfurl: func(_ context.Context, _ core.App, url string, actor *policy.Actor) (Unfurl, error) {
			f.calls++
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
		answers: map[string]Unfurl{"https://git.test/acme/issues/1": {"type": TypeIssue, "id": "1", "title": "Bug", "labels": []any{}}},
		errs: map[string]error{
			"https://git.test/private": &UnfurlError{Message: "Not found"},
			"https://git.test/broken":  errors.New("database is down"),
		},
	}
	last := &fakeProvider{answers: map[string]Unfurl{
		"https://git.test/acme/issues/1": {"type": TypeURL, "title": "Never used"},
		"https://example.com":            {"type": TypeURL, "url": "https://example.com", "title": "Example", "secret": "kept out"},
	}}
	Register(app, deps, files.Config{SecretKey: "secret"}, first.provider("first"), nil, last.provider("last"))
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
	if issue["type"] != TypeIssue || issue["title"] != "Bug" || issue["labels"] == nil {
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

	// A URL no provider knows is not cached.
	post("https://nobody.test", http.StatusNoContent)
	post("https://nobody.test", http.StatusNoContent)
	if first.calls != calls+2 {
		t.Errorf("calls = %d, want %d", first.calls, calls+2)
	}

	// Other errors fail the request.
	user.Post("/api/urls.unfurl", map[string]any{"url": "https://git.test/broken"}).Expect(t, http.StatusInternalServerError)

	// Clearing the team's unfurls asks the providers again.
	ClearUnfurls(team.Id)
	calls = first.calls
	post("https://git.test/acme/issues/1", http.StatusOK)
	if first.calls != calls+1 {
		t.Errorf("a cleared unfurl was not asked for again")
	}
}
