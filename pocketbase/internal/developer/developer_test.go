package developer_test

// The Node server has no tests for server/routes/api/developer; these cover
// what its handlers do.

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/developer"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/notifications"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

type fixture struct {
	app     core.App
	handler http.Handler
	jobs    *testutil.Jobs
	team    *core.Record
	admin   *core.Record
}

func setup(t *testing.T, environment string) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	f := &fixture{app: app, jobs: &testutil.Jobs{}}
	deps := service.Deps{
		Auth: auth.Config{URL: "https://outline.test"}, SecretKey: "test-secret",
		Content: stub, Collab: stub, Jobs: f.jobs,
	}.WithDefaults(app)
	events.Register(app, deps.Events, append([]string{"users"}, notifications.Audited...)...)
	developer.Register(app, deps, environment)
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.handler = testutil.Handler(t, app)
	return f
}

func (f *fixture) post(t *testing.T, path string, body map[string]any) testutil.Response {
	return testutil.NewClient(t, f.app, f.handler, f.admin).Post(path, body)
}

func list(res testutil.Response, key string) []map[string]any {
	items, _ := res.Data()[key].([]any)
	out := make([]map[string]any, len(items))
	for i, it := range items {
		out[i], _ = it.(map[string]any)
	}
	return out
}

func TestOnlyInDevelopment(t *testing.T) {
	for _, env := range []string{"", "production", "test"} {
		f := setup(t, env)
		for _, path := range []string{"/api/developer.create_test_users", "/api/developer.create_test_notifications"} {
			f.post(t, path, nil).Expect(t, http.StatusNotFound)
		}
	}
}

func TestRequiresAuthentication(t *testing.T) {
	f := setup(t, "development")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/developer.create_test_users", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rec.Code)
	}
}

func TestCreateTestUsers(t *testing.T) {
	f := setup(t, "development")

	// Turn on SMTP (EMAIL_ENABLED), so invites are emailed.
	s := f.app.Settings()
	s.SMTP.Enabled, s.SMTP.Host = true, "smtp.example.com"
	if err := f.app.Save(s); err != nil {
		t.Fatal(err)
	}
	res := f.post(t, "/api/developer.create_test_users", map[string]any{"count": "3"}).Expect(t, http.StatusOK)

	created := list(res, "users")
	if len(created) != 3 {
		t.Fatalf("created %d users, want 3", len(created))
	}
	for _, u := range created {
		rec, err := f.app.FindRecordById("users", u["id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		name := rec.GetString("name")
		if !strings.HasSuffix(name, " Tester") || !strings.HasSuffix(rec.GetString("email"), "@example.com") ||
			rec.GetString("email")[:5] != strings.ToLower(name[:5]) {
			t.Fatalf("unexpected test user %q <%s>", name, rec.GetString("email"))
		}
		if rec.GetString("role") != "member" || rec.GetString("teamId") != f.team.Id || rec.GetString("invitedById") != f.admin.Id {
			t.Fatalf("unexpected test user %v", rec)
		}

		// Marked active, so they are not listed as invited, and updated then
		// as Sequelize's save does.
		if active := rec.GetDateTime("lastActiveAt"); active.IsZero() || !rec.GetDateTime("updatedAt").Equal(active) {
			t.Fatalf("the test user is not active: %v", rec)
		}
		if _, ok := u["email"]; ok {
			t.Fatal("presentUser without options leaves out the email")
		}
	}

	// userInviter audits the invites and emails them.
	if n := countRecords(t, f.app, "events", dbx.HashExp{"name": "users.invite"}); n != 3 {
		t.Fatalf("%d users.invite events, want 3", n)
	}
	if n := len(f.jobs.Named("EmailTask")); n != 3 {
		t.Fatalf("%d invite emails, want 3", n)
	}
}

func TestCreateTestUsersCount(t *testing.T) {
	f := setup(t, "development")
	if n := len(list(f.post(t, "/api/developer.create_test_users", nil).Expect(t, http.StatusOK), "users")); n != 10 {
		t.Fatalf("default count created %d users, want 10", n)
	}

	// Math.min(count, 100) caps before Array() needs a whole number.
	for _, big := range []any{150, 150.5, "1e3", "1e400"} {
		if n := len(list(f.post(t, "/api/developer.create_test_users", map[string]any{"count": big}).Expect(t, http.StatusOK), "users")); n != 100 {
			t.Fatalf("count %v created %d users, want 100", big, n)
		}
	}
	for _, bad := range []any{"many", -1, 1.5, "-1e400"} {
		f.post(t, "/api/developer.create_test_users", map[string]any{"count": bad}).Expect(t, http.StatusBadRequest)
	}
}

func TestCreateTestNotifications(t *testing.T) {
	f := setup(t, "development")
	other := testutil.User(t, f.app, f.team, "other@acme.test", "member")
	testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "alien@other.test", "member")
	doc := testutil.Save(t, f.app, "documents", map[string]any{
		"title": "Doc", "urlId": "dev0000001", "teamId": f.team.Id, "createdById": f.admin.Id,
		"lastModifiedById": f.admin.Id, "publishedAt": types.NowDateTime(), "content": content.EmptyDoc,
	})

	// Drafts, templates and trial imports are not in the Document default
	// scope, so they are never linked.
	for i, extra := range []map[string]any{
		{"publishedAt": ""},
		{"template": true},
		{"sourceMetadata": map[string]any{"trial": true}},
	} {
		data := map[string]any{
			"title": "Hidden", "urlId": fmt.Sprintf("dev000010%d", i), "teamId": f.team.Id, "createdById": f.admin.Id,
			"lastModifiedById": f.admin.Id, "publishedAt": types.NowDateTime(), "content": content.EmptyDoc,
		}
		maps.Copy(data, extra)
		testutil.Save(t, f.app, "documents", data)
	}

	res := f.post(t, "/api/developer.create_test_notifications", map[string]any{"count": 5}).Expect(t, http.StatusOK)
	if n := len(list(res, "notifications")); n != 5 {
		t.Fatalf("presented %d notifications, want 5", n)
	}
	recs, err := f.app.FindAllRecords("notifications")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 5 {
		t.Fatalf("%d notifications, want 5", len(recs))
	}
	events := []string{"documents.update", "comments.create", "documents.mentioned", "comments.mentioned", "documents.add_user"}
	for _, n := range recs {
		if n.GetString("userId") != f.admin.Id || n.GetString("teamId") != f.team.Id ||
			n.GetString("actorId") != other.Id || n.GetString("documentId") != doc.Id ||
			!slices.Contains(events, n.GetString("event")) {
			t.Fatalf("unexpected notification %v", n)
		}
	}
	if n := countRecords(t, f.app, "events", dbx.HashExp{"name": "notifications.create"}); n != 5 {
		t.Fatalf("%d notifications.create events, want 5", n)
	}
}

// With no one else in the workspace and no documents, the actor is the
// user and notifications link no document.
func TestCreateTestNotificationsAlone(t *testing.T) {
	f := setup(t, "development")
	f.post(t, "/api/developer.create_test_notifications", map[string]any{"count": 2}).Expect(t, http.StatusOK)
	recs, err := f.app.FindAllRecords("notifications")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range recs {
		if n.GetString("actorId") != f.admin.Id || n.GetString("documentId") != "" {
			t.Fatalf("unexpected notification %v", n)
		}
	}
	if len(recs) != 2 {
		t.Fatalf("%d notifications, want 2", len(recs))
	}
}

func countRecords(t *testing.T, app core.App, collection string, where dbx.Expression) int {
	t.Helper()
	n, err := app.CountRecords(collection, where)
	if err != nil {
		t.Fatal(fmt.Errorf("count %s: %w", collection, err))
	}
	return int(n)
}
