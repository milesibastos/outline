package links

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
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

	// The response does not change the unfurl, which is cached and shared
	// by concurrent requests.
	if _, ok := first.answers["https://git.test/acme/issues/1"]["ok"]; ok {
		t.Error("the response changed the cached unfurl")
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

	// Connecting or removing an embed integration clears the team's
	// unfurls, so the providers are asked again.
	integration := testutil.Save(t, app, "integrations", map[string]any{
		"teamId": team.Id, "userId": member.Id, "service": "github", "type": "embed",
	})
	calls = first.calls
	post("https://git.test/acme/issues/1", http.StatusOK)
	testutil.Set(t, app, integration, "settings", map[string]any{"gitea": map[string]any{"url": "https://git.test"}})
	post("https://git.test/acme/issues/1", http.StatusOK)
	testutil.Set(t, app, integration, "deletedAt", time.Now().UTC().Format(time.RFC3339))
	post("https://git.test/acme/issues/1", http.StatusOK)
	if first.calls != calls+3 {
		t.Errorf("calls = %d, want %d: integration changes did not clear the unfurls", first.calls, calls+3)
	}

	// Other updates keep them.
	integration, err := app.FindRecordById("integrations", integration.Id)
	if err != nil {
		t.Fatal(err)
	}
	testutil.Set(t, app, integration, "events", []string{"issues"})
	post("https://git.test/acme/issues/1", http.StatusOK)
	if first.calls != calls+3 {
		t.Errorf("calls = %d, want %d: an unrelated update cleared the unfurls", first.calls, calls+3)
	}

	// Linking an account, such as Figma's, clears the user's unfurls and
	// keeps the other members'.
	other := testutil.NewClient(t, app, handler, testutil.User(t, app, team, "other@acme.test", "member"))
	other.Post("/api/urls.unfurl", map[string]any{"url": "https://git.test/acme/issues/1"}).Expect(t, http.StatusOK)
	calls = first.calls
	account := testutil.Save(t, app, "integrations", map[string]any{
		"teamId": team.Id, "userId": member.Id, "service": "figma", "type": "linkedAccount",
	})
	post("https://git.test/acme/issues/1", http.StatusOK)
	other.Post("/api/urls.unfurl", map[string]any{"url": "https://git.test/acme/issues/1"}).Expect(t, http.StatusOK)
	if first.calls != calls+1 {
		t.Errorf("calls = %d, want %d: linking an account cleared other users' unfurls or kept the user's", first.calls, calls+1)
	}

	// The copy of the account's avatar into its settings keeps them.
	testutil.Set(t, app, account, "settings", map[string]any{"figma": map[string]any{"account": map[string]any{"avatarUrl": "/api/attachments.redirect"}}})
	post("https://git.test/acme/issues/1", http.StatusOK)
	if first.calls != calls+1 {
		t.Errorf("calls = %d, want %d: a linked account's settings cleared the unfurls", first.calls, calls+1)
	}
}

func TestAskProviders(t *testing.T) {
	app := testutil.App(t)
	answer := Unfurl{"type": present.UnfurlTypeURL, "title": "Example"}
	u := &unfurler{providers: sortProviders([]*UnfurlProvider{{
		Name: "no expiry",
		Unfurl: func(_ context.Context, _ core.App, url string, _ *policy.Actor) (Unfurl, error) {
			if url == "https://nil.test" {
				// A typed nil is an UnfurlError too.
				var err *UnfurlError
				return nil, err
			}
			return answer, nil
		},
	}})}

	// An unfurl without an expiry is cached for urls.unfurl's default.
	unfurl, ttl, ok, err := u.ask(context.Background(), app, nil, "https://example.com")
	if unfurl["title"] != "Example" || ttl != unfurlExpiry || !ok || err != nil {
		t.Errorf("ask = %v, %v, %v, %v", unfurl, ttl, ok, err)
	}
	unfurl, ttl, ok, err = u.ask(context.Background(), app, nil, "https://nil.test")
	if unfurl != nil || ttl != unfurlErrorExpiry || !ok || err != nil {
		t.Errorf("ask typed nil = %v, %v, %v, %v", unfurl, ttl, ok, err)
	}
}

func TestUnfurlOvertakenByClear(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	actor := policy.NewActor(testutil.User(t, app, team, "user@acme.test", "member"), team)
	calls := 0
	u := &unfurler{providers: sortProviders([]*UnfurlProvider{{
		Name: "clearing",
		Unfurl: func(context.Context, core.App, string, *policy.Actor) (Unfurl, error) {
			calls++

			// An integration changes while the first unfurl runs.
			if calls == 1 {
				clearUnfurls(team.Id, "")
			}
			return Unfurl{"type": present.UnfurlTypeURL, "title": "Example"}, nil
		},
		CacheExpiry: time.Minute,
	}})}

	// The unfurl a clear overtook is returned but not cached; the next one
	// is cached.
	for range 3 {
		unfurl, err := u.external(context.Background(), app, actor, "https://example.com")
		if err != nil || unfurl["title"] != "Example" {
			t.Fatalf("external = %v, %v", unfurl, err)
		}
	}
	if calls != 2 {
		t.Errorf("calls = %d, want 2", calls)
	}
}
