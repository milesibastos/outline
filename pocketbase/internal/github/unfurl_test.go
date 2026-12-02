package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// GitHub.parseUrl and GitHub.unfurl have no Node tests.

func TestParseURL(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want *resource
	}{
		{"https://github.com/acme/api/issues/12", &resource{Type: present.UnfurlTypeIssue, Owner: "acme", Repo: "api", ID: 12}},
		{"https://github.com/acme/api/pull/7", &resource{Type: present.UnfurlTypePR, Owner: "acme", Repo: "api", ID: 7}},
		{"https://github.com/acme/api/pull/7/files", &resource{Type: present.UnfurlTypePR, Owner: "acme", Repo: "api", ID: 7}},
		{"https://github.com/orgs/acme/projects/3", &resource{Type: present.UnfurlTypeProject, Owner: "acme", OwnerType: "orgs", ID: 3}},
		{"https://github.com/users/ana/projects/1/views/2", &resource{Type: present.UnfurlTypeProject, Owner: "ana", OwnerType: "users", ID: 1}},
		{"https://GitHub.com/acme/api/issues/12", &resource{Type: present.UnfurlTypeIssue, Owner: "acme", Repo: "api", ID: 12}},
		{"https://github.com/acme/api", nil},
		{"https://github.com/acme/api/issues/new", nil},
		{"https://github.com/acme/api/discussions/1", nil},
		{"https://gitlab.com/acme/api/issues/1", nil},
		{"https://github.com/orgs//projects/1", nil},
	} {
		got := parseURL(tc.url)
		if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("%s: %+v, want %+v", tc.url, got, tc.want)
		}
	}
}

func TestUnfurl(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	actor := policy.NewActor(f.admin, f.team)
	unfurl := func(url string) (links.Unfurl, error) { return f.p.unfurl(ctx, f.app, url, actor) }

	// Without a GitHub integration nothing unfurls.
	if u, err := unfurl("https://github.com/acme/api/issues/12"); u != nil || err != nil {
		t.Fatalf("unfurled without an integration: %v %v", u, err)
	}

	// The installation on the resource's owner is preferred.
	f.integration(t, 2, "other", "")
	f.integration(t, 1, "acme", "")
	f.gh.set("POST api.github.com/app/installations/2/access_tokens", 201, `{"token":"other-token","expires_at":"2099-01-01T00:00:00Z"}`)

	f.gh.set("GET api.github.com/repos/acme/api/issues/12", 200, `{
		"html_url": "https://github.com/acme/api/issues/12", "number": 12, "title": "Crash", "body_text": "It crashes",
		"user": {"login": "ana", "avatar_url": "https://avatars.test/ana"}, "state": "closed", "state_reason": "completed",
		"created_at": "2026-01-02T03:04:05Z", "labels": [{"name": "bug", "color": "d73a4a"}]
	}`)
	u, err := unfurl("https://github.com/acme/api/issues/12")
	if err != nil {
		t.Fatal(err)
	}
	want := `{"author":{"avatarUrl":"https://avatars.test/ana","name":"ana"},"createdAt":"2026-01-02T03:04:05Z","description":"It crashes","id":"#12","labels":[{"color":"#d73a4a","name":"bug"}],"state":{"color":"#8250df","name":"completed"},"title":"Crash","type":"issue","url":"https://github.com/acme/api/issues/12"}`
	if got, _ := json.Marshal(u); string(got) != want {
		t.Errorf("issue unfurl\n got %s\nwant %s", got, want)
	}
	last := len(f.gh.headers) - 1
	if f.gh.headers[last].Get("Authorization") != "Bearer installation-token" || f.gh.headers[last].Get("Accept") != mediaText {
		t.Errorf("issue request headers %v", f.gh.headers[last])
	}

	// The owner is matched whatever its case.
	f.gh.set("GET api.github.com/repos/ACME/api/issues/14", 200, `{"number": 14, "state": "open", "labels": []}`)
	if _, err := unfurl("https://github.com/ACME/api/issues/14"); err != nil {
		t.Fatal(err)
	}
	if last := len(f.gh.headers) - 1; f.gh.headers[last].Get("Authorization") != "Bearer installation-token" {
		t.Errorf("owner in another case used %q", f.gh.headers[last].Get("Authorization"))
	}

	// A closed issue that was not completed is canceled.
	f.gh.set("GET api.github.com/repos/acme/api/issues/13", 200, `{"number": 13, "state": "closed", "state_reason": "not_planned", "labels": []}`)
	if u, err := unfurl("https://github.com/acme/api/issues/13"); err != nil || u["state"].(map[string]any)["name"] != "canceled" || u["author"].(map[string]any)["name"] != "" {
		t.Errorf("canceled issue %v %v", u, err)
	}

	// Pull requests: merged, and open drafts.
	f.gh.set("GET api.github.com/repos/acme/api/pulls/7", 200, `{
		"html_url": "https://github.com/acme/api/pull/7", "number": 7, "title": "Fix", "body": "Fixes #12",
		"user": {"login": "bo", "avatar_url": "https://avatars.test/bo"}, "state": "closed", "merged": true, "draft": false,
		"created_at": "2026-01-03T00:00:00Z"
	}`)
	u, err = unfurl("https://github.com/acme/api/pull/7")
	want = `{"author":{"avatarUrl":"https://avatars.test/bo","name":"bo"},"createdAt":"2026-01-03T00:00:00Z","description":"Fixes #12","id":"#7","state":{"color":"#8250df","draft":false,"name":"merged"},"title":"Fix","type":"pull","url":"https://github.com/acme/api/pull/7"}`
	if got, _ := json.Marshal(u); err != nil || string(got) != want {
		t.Errorf("pull unfurl\n got %s %v\nwant %s", got, err, want)
	}
	f.gh.set("GET api.github.com/repos/acme/api/pulls/8", 200, `{"number": 8, "state": "open", "draft": true, "user": {"login": "bo"}}`)
	if u, err := unfurl("https://github.com/acme/api/pull/8"); err != nil || u["state"].(map[string]any)["color"] != "#848d97" {
		t.Errorf("draft pull %v %v", u, err)
	}

	// A resource GitHub does not return is an unfurl error.
	_, err = unfurl("https://github.com/acme/api/issues/404")
	var unfurlErr *links.UnfurlError
	if !errors.As(err, &unfurlErr) {
		t.Errorf("missing issue: %v", err)
	}

	// Projects come from the GraphQL API.
	f.gh.set("POST api.github.com/graphql", 200, `{"data": {"organization": {"projectV2": {
		"number": 3, "title": "Roadmap", "shortDescription": null, "url": "https://github.com/orgs/acme/projects/3",
		"createdAt": "2026-01-01T00:00:00Z", "closed": true
	}}}}`)
	u, err = unfurl("https://github.com/orgs/acme/projects/3")
	want = `{"color":"#8250df","createdAt":"2026-01-01T00:00:00Z","description":null,"id":"#3","labels":[],"lead":null,"name":"Roadmap","state":{"color":"#8250df","name":"completed","type":"completed"},"targetDate":null,"type":"project","url":"https://github.com/orgs/acme/projects/3"}`
	if got, _ := json.Marshal(u); err != nil || string(got) != want {
		t.Errorf("project unfurl\n got %s %v\nwant %s", got, err, want)
	}
	f.gh.set("POST api.github.com/graphql", 200, `{"data": {"user": null}, "errors": [{"message": "Could not resolve to a User"}]}`)
	if _, err := unfurl("https://github.com/users/nobody/projects/1"); !errors.As(err, &unfurlErr) || unfurlErr.Message != "Resource not found" {
		t.Errorf("missing project: %v", err)
	}

	// Other URLs, and no actor, are not GitHub's to unfurl.
	if u, err := unfurl("https://github.com/acme/api"); u != nil || err != nil {
		t.Errorf("repository unfurled: %v %v", u, err)
	}
	if u, err := f.p.unfurl(ctx, f.app, "https://github.com/acme/api/issues/12", nil); u != nil || err != nil {
		t.Errorf("unfurled without an actor: %v %v", u, err)
	}

	// Through urls.unfurl.
	body := testutil.NewClient(t, f.app, f.handler, f.admin).
		Post("/api/urls.unfurl", map[string]any{"url": "https://github.com/acme/api/pull/7"}).Expect(t, http.StatusOK).JSON
	if body["type"] != "pull" || body["title"] != "Fix" {
		t.Errorf("urls.unfurl: %v", body)
	}
}
