package teams_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/teams"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

type fixture struct {
	app     core.App
	handler http.Handler
	jobs    *testutil.Jobs
	team    *core.Record
	admin   *core.Record
	member  *core.Record
	// slack is the workspace's sign-in provider, as buildTeam gives one.
	slack *core.Record
}

// setup registers the endpoints of a self-hosted deployment, or of a
// cloud-hosted one at https://outline.test, as main.go does.
func setup(t *testing.T, cloudHosted bool) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	jobs := &testutil.Jobs{}
	cfg := auth.Config{URL: "http://localhost:3000"}
	if cloudHosted {
		cfg = auth.Config{URL: "https://outline.test", CloudHosted: true}
	}
	deps := service.Deps{Auth: cfg, Content: stub, Collab: stub, Jobs: jobs}.WithDefaults(app)
	events.Register(app, deps.Events, collections.Audited...)
	auth.Register(app, cfg, nil)
	collections.Register(app, deps)
	teams.Register(app, deps)

	f := &fixture{app: app, jobs: jobs}
	f.team = testutil.Save(t, app, "teams", map[string]any{"name": "Acme", "subdomain": "acme", "guestSignin": true})
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.member = testutil.User(t, app, f.team, "member@acme.test", "member")
	f.slack = f.provider(t, f.team, "slack")
	handler := testutil.Handler(t, app)
	f.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A cloud-hosted session only opens its workspace's subdomain.
		if cloudHosted && r.Host == "example.com" {
			team, _ := app.FindRecordById("teams", f.team.Id)
			r.Host = team.GetString("subdomain") + ".outline.test"
		}
		handler.ServeHTTP(w, r)
	})
	return f
}

func (f *fixture) as(t *testing.T, user *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, user)
}

// provider connects a sign-in provider to the workspace.
func (f *fixture) provider(t *testing.T, team *core.Record, name string) *core.Record {
	return testutil.Save(t, f.app, "authentication_providers", map[string]any{
		"teamId": team.Id, "name": name, "providerId": uuid.NewString(),
	})
}

func (f *fixture) find(t *testing.T, collection, id string) *core.Record {
	t.Helper()
	rec, err := f.app.FindRecordById(collection, id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func (f *fixture) count(t *testing.T, collection string, where dbx.Expression) int {
	t.Helper()
	n, err := f.app.CountRecords(collection, where)
	if err != nil {
		t.Fatal(err)
	}
	return int(n)
}

// enableEmail turns SMTP on, Outline's EMAIL_ENABLED.
func (f *fixture) enableEmail(t *testing.T) {
	t.Helper()
	settings := f.app.Settings()
	settings.SMTP.Enabled = true
	settings.SMTP.Host = "localhost"
	settings.SMTP.Port = 25
	if err := f.app.Save(settings); err != nil {
		t.Fatal(err)
	}
}

// anonymous posts without a session.
func (f *fixture) anonymous(path string, body map[string]any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func abilities(t *testing.T, res testutil.Response) map[string]any {
	t.Helper()
	policies, _ := res.JSON["policies"].([]any)
	if len(policies) != 1 {
		t.Fatalf("expected one policy, got %v", res.JSON["policies"])
	}
	return policies[0].(map[string]any)["abilities"].(map[string]any)
}
