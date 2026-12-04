package webhooks_test

// Mirrors plugins/webhooks/server/api/webhookSubscriptions.test.ts.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/vault"
	"github.com/milesibastos/outline/pocketbase/internal/webhooks"
)

const secretKey = "5a1e0c2f8b3d4e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f"

type fixture struct {
	app           core.App
	handler       http.Handler
	events        *testutil.Events
	team          *core.Record
	admin, member *core.Record
}

func setup(t *testing.T, cloudHosted bool) *fixture {
	t.Helper()
	app := testutil.App(t)
	f := &fixture{app: app, events: &testutil.Events{}}
	deps := service.Deps{
		Auth: auth.Config{CloudHosted: cloudHosted}, SecretKey: secretKey, Events: f.events,
	}.WithDefaults(app)
	events.Register(app, deps.Events, webhooks.Audited...)
	webhooks.Register(app, deps)
	f.team = testutil.Team(t, app, "Acme")
	if cloudHosted {
		// Cloud sessions are only valid on their workspace's host, which is
		// httptest's.
		f.team.Set("domain", "example.com")
		if err := app.Save(f.team); err != nil {
			t.Fatal(err)
		}
	}
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.member = testutil.User(t, app, f.team, "member@acme.test", "member")
	f.handler = testutil.Handler(t, app)
	return f
}

func (f *fixture) as(t *testing.T, u *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, u)
}

// subscription is buildWebhookSubscription.
func (f *fixture) subscription(t *testing.T, data map[string]any) *core.Record {
	t.Helper()
	rec := map[string]any{
		"teamId": f.team.Id, "createdById": f.admin.Id, "name": "Test webhook",
		"url": "https://www.example.com", "events": []string{"*"}, "enabled": true,
	}
	for k, v := range data {
		if k == "secret" {
			enc, err := vault.Encrypt(secretKey, v)
			if err != nil {
				t.Fatal(err)
			}
			v = enc
		}
		rec[k] = v
	}
	return testutil.Save(t, f.app, webhooks.Subscriptions, rec)
}

func (f *fixture) secret(t *testing.T, rec *core.Record) string {
	t.Helper()
	got, err := f.app.FindRecordById(webhooks.Subscriptions, rec.Id)
	if err != nil {
		t.Fatal(err)
	}
	s, err := webhooks.Secret(secretKey, got)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRoutesNeedAnAdmin(t *testing.T) {
	f := setup(t, false)
	s := f.subscription(t, nil)
	for _, route := range []string{"list", "create", "update", "delete"} {
		path := "/api/webhookSubscriptions." + route
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "Authentication required") {
			t.Errorf("%s anonymous: %d %s", route, rec.Code, rec.Body)
		}
		res := f.as(t, f.member).Post(path, map[string]any{"id": s.Id}).Expect(t, http.StatusForbidden)
		if res.JSON["message"] != "Admin role required" {
			t.Errorf("%s member: %v", route, res.JSON["message"])
		}
	}
}

func TestListTeamSubscriptions(t *testing.T) {
	f := setup(t, false)
	for range 5 {
		f.subscription(t, nil)
	}
	other := testutil.Team(t, f.app, "Other")
	otherAdmin := testutil.User(t, f.app, other, "admin@other.test", "admin")
	f.subscription(t, map[string]any{"teamId": other.Id, "createdById": otherAdmin.Id})

	items := f.as(t, f.admin).Post("/api/webhookSubscriptions.list", nil).Expect(t, http.StatusOK).List()
	if len(items) != 5 {
		t.Fatalf("listed %d", len(items))
	}
	if by, _ := items[0]["createdBy"].(map[string]any); by["id"] != f.admin.Id {
		t.Fatalf("createdBy = %v", items[0]["createdBy"])
	}
}

func TestListQuery(t *testing.T) {
	f := setup(t, false)
	for _, name := range []string{"Production Webhook", "Staging Webhook", "Development Hook"} {
		f.subscription(t, map[string]any{"name": name})
	}
	list := func(query string) []map[string]any {
		return f.as(t, f.admin).Post("/api/webhookSubscriptions.list", map[string]any{"query": query}).Expect(t, http.StatusOK).List()
	}
	if items := list("webhook"); len(items) != 2 {
		t.Fatalf("webhook: %d", len(items))
	}
	if items := list("PRODUCTION"); len(items) != 1 || items[0]["name"] != "Production Webhook" {
		t.Fatalf("PRODUCTION: %v", items)
	}

	// LIKE wildcards are plain characters.
	f.subscription(t, map[string]any{"name": "release_hook"})
	if items := list("e_h"); len(items) != 1 {
		t.Fatalf("e_h: %v", items)
	}
	if items := list("nonexistent"); len(items) != 0 {
		t.Fatalf("nonexistent: %v", items)
	}
}

func TestCreate(t *testing.T) {
	f := setup(t, false)
	res := f.as(t, f.admin).Post("/api/webhookSubscriptions.create", map[string]any{
		"name": "Test webhook", "url": "https://www.example.com", "events": []string{"comments", ""}, "secret": "Test secret",
	}).Expect(t, http.StatusOK)
	d := res.Data()
	if d["name"] != "Test webhook" || d["url"] != "https://www.example.com" || d["secret"] != "Test secret" || d["enabled"] != true {
		t.Fatalf("data = %v", d)
	}
	if ev := d["events"].([]any); len(ev) != 1 || ev[0] != "comments" {
		t.Fatalf("events = %v", ev)
	}

	// The secret is stored encrypted.
	rec, _ := f.app.FindRecordById(webhooks.Subscriptions, d["id"].(string))
	if stored := rec.GetString("secret"); stored == "" || strings.Contains(stored, "Test secret") {
		t.Fatalf("stored secret = %q", stored)
	}
	if !f.events.Has("webhookSubscriptions.create") {
		t.Fatalf("events = %v", f.events.All())
	}

	// Like a BLOB column in Node's changesets, the secret is not audited.
	for _, e := range f.events.All() {
		if e.Changes == nil {
			continue
		}
		if _, ok := e.Changes.Attributes["secret"]; ok {
			t.Fatalf("%s changes include the secret", e.Name)
		}
	}
}

func TestCreateInputRules(t *testing.T) {
	f := setup(t, false)
	for _, body := range []map[string]any{
		{"name": "   ", "url": "https://www.example.com", "events": []string{"*"}},
		{"name": "Test webhook", "url": "https://www.example.com", "events": []any{"*", nil}},
	} {
		f.as(t, f.admin).Post("/api/webhookSubscriptions.create", body).Expect(t, http.StatusBadRequest)
	}
}

func TestCreateURLRules(t *testing.T) {
	body := map[string]any{"name": "Test webhook", "url": "http://www.example.com", "events": []string{"comments"}}
	cloud := setup(t, true)
	cloud.as(t, cloud.admin).Post("/api/webhookSubscriptions.create", body).Expect(t, http.StatusBadRequest)
	self := setup(t, false)
	res := self.as(t, self.admin).Post("/api/webhookSubscriptions.create", body).Expect(t, http.StatusOK)
	if res.Data()["url"] != "http://www.example.com" {
		t.Fatalf("data = %v", res.Data())
	}
	for _, url := range []string{
		"not a url", "ftp://example.com", "https://" + strings.Repeat("a", 1024) + ".com",
		"http://:80", "http://example.com/a b", "http://example.com:99999", "http://exa_mple.com",
	} {
		body["url"] = url
		self.as(t, self.admin).Post("/api/webhookSubscriptions.create", body).Expect(t, http.StatusBadRequest)
	}
	for _, url := range []string{"http://localhost:3000/hook", "http://10.0.0.1/hook", "http://[::1]:8080/"} {
		body["url"] = url
		self.as(t, self.admin).Post("/api/webhookSubscriptions.create", body).Expect(t, http.StatusOK)
	}

	// Cloud hosted urls need a top-level domain or an IP address.
	for _, url := range []string{"https://intranet", "https://.com", "https://host.123", "https://intranet."} {
		body["url"] = url
		cloud.as(t, cloud.admin).Post("/api/webhookSubscriptions.create", body).Expect(t, http.StatusBadRequest)
	}
	for _, url := range []string{"https://hooks.example.com/x", "https://[2001:db8::1]/"} {
		body["url"] = url
		cloud.as(t, cloud.admin).Post("/api/webhookSubscriptions.create", body).Expect(t, http.StatusOK)
	}
}

func TestCreateLimit(t *testing.T) {
	f := setup(t, false)
	for range 10 {
		f.subscription(t, nil)
	}
	res := f.as(t, f.admin).Post("/api/webhookSubscriptions.create", map[string]any{
		"name": "One more", "url": "https://www.example.com", "events": []string{"*"},
	}).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "You have reached the limit of 10 webhooks" {
		t.Fatalf("message = %v", res.JSON["message"])
	}
}

func TestUpdate(t *testing.T) {
	f := setup(t, false)
	s := f.subscription(t, map[string]any{"enabled": false})
	res := f.as(t, f.admin).Post("/api/webhookSubscriptions.update", map[string]any{
		"id": s.Id, "name": "Renamed", "url": "https://www.example.com/hook", "events": []string{"documents"},
	}).Expect(t, http.StatusOK)
	d := res.Data()
	if d["name"] != "Renamed" || d["url"] != "https://www.example.com/hook" || d["enabled"] != true || d["secret"] != nil {
		t.Fatalf("data = %v", d)
	}
	if !f.events.Has("webhookSubscriptions.update") {
		t.Fatalf("events = %v", f.events.All())
	}
}

func TestUpdateSecret(t *testing.T) {
	f := setup(t, false)
	body := func(s *core.Record, extra map[string]any) map[string]any {
		b := map[string]any{"id": s.Id, "name": "Updated webhook name", "url": "https://www.example.com", "events": []string{"*"}}
		for k, v := range extra {
			b[k] = v
		}
		return b
	}
	kept := f.subscription(t, map[string]any{"secret": "Test secret"})
	f.as(t, f.admin).Post("/api/webhookSubscriptions.update", body(kept, nil)).Expect(t, http.StatusOK)
	if got := f.secret(t, kept); got != "Test secret" {
		t.Fatalf("omitted: secret = %q", got)
	}
	for _, clear := range []any{"", nil} {
		s := f.subscription(t, map[string]any{"secret": "Test secret"})
		f.as(t, f.admin).Post("/api/webhookSubscriptions.update", body(s, map[string]any{"secret": clear})).Expect(t, http.StatusOK)
		if got := f.secret(t, s); got != "" {
			t.Fatalf("%v: secret = %q", clear, got)
		}
	}
	none := f.subscription(t, nil)
	f.as(t, f.admin).Post("/api/webhookSubscriptions.update", body(none, map[string]any{"secret": "New"})).Expect(t, http.StatusOK)
	if got := f.secret(t, none); got != "New" {
		t.Fatalf("set: secret = %q", got)
	}
}

func TestDelete(t *testing.T) {
	f := setup(t, false)
	s := f.subscription(t, nil)
	res := f.as(t, f.admin).Post("/api/webhookSubscriptions.delete", map[string]any{"id": s.Id}).Expect(t, http.StatusOK)
	if res.JSON["success"] != true {
		t.Fatalf("body = %v", res.JSON)
	}
	got, _ := f.app.FindRecordById(webhooks.Subscriptions, s.Id)
	if got.GetDateTime("deletedAt").IsZero() {
		t.Fatal("not soft-deleted")
	}
	ev := f.events.All()
	if last := ev[len(ev)-1]; last.Name != "webhookSubscriptions.delete" || last.Data["name"] != "Test webhook" {
		t.Fatalf("event = %+v", last)
	}
	f.as(t, f.admin).Post("/api/webhookSubscriptions.delete", map[string]any{"id": s.Id}).Expect(t, http.StatusNotFound)
	if n := len(f.as(t, f.admin).Post("/api/webhookSubscriptions.list", nil).Expect(t, http.StatusOK).List()); n != 0 {
		t.Fatalf("listed %d", n)
	}

	// Another team's admin cannot touch it.
	s2 := f.subscription(t, nil)
	other := testutil.Team(t, f.app, "Other")
	outsider := testutil.User(t, f.app, other, "admin@other.test", "admin")
	f.as(t, outsider).Post("/api/webhookSubscriptions.delete", map[string]any{"id": s2.Id}).Expect(t, http.StatusForbidden)
}

// Ports server/models/validators/IsUrl.test.ts, which validates a webhook
// subscription's url: here through webhookSubscriptions.create.
func TestIsUrl(t *testing.T) {
	validate := func(t *testing.T, f *fixture, url string, status int) {
		t.Helper()
		body := map[string]any{"name": "Test webhook", "url": url, "events": []string{"*"}}
		res := f.as(t, f.admin).Post("/api/webhookSubscriptions.create", body).Expect(t, status)

		// A rejection must be the url's, not another field's.
		if msg, _ := res.JSON["message"].(string); status != http.StatusOK && !strings.HasPrefix(msg, "url: ") {
			t.Fatalf("expected the url rejected, got %q", msg)
		}
	}
	t.Run("when cloud hosted", func(t *testing.T) {
		f := setup(t, true)
		t.Run("should allow urls with a top-level domain", func(t *testing.T) {
			validate(t, f, "https://example.com", http.StatusOK)
		})
		t.Run("should reject urls without a top-level domain", func(t *testing.T) {
			validate(t, f, "https://webhook", http.StatusBadRequest)
		})
	})
	self := setup(t, false)
	t.Run("self hosted", func(t *testing.T) {
		f := self
		t.Run("should allow urls with a top-level domain", func(t *testing.T) {
			validate(t, f, "https://example.com", http.StatusOK)
		})
		t.Run("should allow urls without a top-level domain", func(t *testing.T) {
			validate(t, f, "http://webhook", http.StatusOK)
		})
	})
	t.Run("should reject urls without a protocol", func(t *testing.T) {
		validate(t, self, "example.com", http.StatusBadRequest)
	})
	t.Run("should reject non-http protocols", func(t *testing.T) {
		validate(t, self, "ftp://example.com", http.StatusBadRequest)
	})
}
