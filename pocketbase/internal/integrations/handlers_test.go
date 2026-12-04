package integrations_test

// Mirrors server/routes/api/integrations/integrations.test.ts.

import (
	"net/http"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

type fixture struct {
	app                  core.App
	handler              http.Handler
	events               *testutil.Events
	team                 *core.Record
	admin, member, guest *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	f := &fixture{app: app, events: &testutil.Events{}}
	deps := service.Deps{Events: f.events}.WithDefaults(app)
	events.Register(app, deps.Events, integrations.Audited...)
	integrations.Register(app, deps)
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.member = testutil.User(t, app, f.team, "member@acme.test", "member")
	f.guest = testutil.User(t, app, f.team, "guest@acme.test", "guest")
	f.handler = testutil.Handler(t, app)
	return f
}

func (f *fixture) as(t *testing.T, u *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, u)
}

// integration is buildIntegration: a Slack post integration of the team by
// default.
func (f *fixture) integration(t *testing.T, data map[string]any) *core.Record {
	t.Helper()
	rec := map[string]any{
		"teamId":   f.team.Id,
		"userId":   f.admin.Id,
		"service":  "slack",
		"type":     "post",
		"events":   []string{"documents.update", "documents.publish"},
		"settings": map[string]any{"serviceTeamId": "T123"},
	}
	for k, v := range data {
		rec[k] = v
	}
	return testutil.Save(t, f.app, integrations.Collection, rec)
}

func (f *fixture) reload(t *testing.T, rec *core.Record) *core.Record {
	t.Helper()
	got, err := f.app.FindRecordById(integrations.Collection, rec.Id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func slackPost(f *fixture) map[string]any {
	return map[string]any{
		"service": "slack", "type": "post",
		"settings": map[string]any{"url": "https://hooks.slack.com/services/secret", "channel": "#general", "channelId": "C123"},
	}
}

func TestUpdatePreservesOmittedSettingsAndEvents(t *testing.T) {
	f := setup(t)
	i := f.reload(t, f.integration(t, nil))
	f.as(t, f.admin).Post("/api/integrations.update", map[string]any{"id": i.Id}).Expect(t, http.StatusOK)
	got := f.reload(t, i)
	if got.GetString("settings") != i.GetString("settings") || got.GetString("events") != i.GetString("events") {
		t.Fatalf("settings/events changed: %s %s", got.GetString("settings"), got.GetString("events"))
	}

	// Like Sequelize, an update that changes nothing is not saved.
	if !got.GetDateTime("updatedAt").Equal(i.GetDateTime("updatedAt")) || f.events.Has("integrations.update") {
		t.Fatalf("no-op update saved: updatedAt %s, events %v", got.GetDateTime("updatedAt"), f.events.All())
	}
}

func TestUpdateReportsTheIDFirst(t *testing.T) {
	f := setup(t)
	res := f.as(t, f.admin).Post("/api/integrations.update", map[string]any{
		"id": "nope", "settings": map[string]any{},
	}).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "id: Invalid UUID" {
		t.Fatalf("message = %v", res.JSON["message"])
	}
}

func TestUpdateEvents(t *testing.T) {
	f := setup(t)
	i := f.integration(t, nil)
	res := f.as(t, f.admin).Post("/api/integrations.update", map[string]any{
		"id": i.Id, "events": []string{"documents.update", "users.create"},
	}).Expect(t, http.StatusOK)
	if d := res.Data(); d["id"] != i.Id || len(d["events"].([]any)) != 1 {
		t.Fatalf("data = %v", d)
	}
	if !f.events.Has("integrations.update") {
		t.Fatalf("events = %v", f.events.All())
	}
}

func TestUpdateRequiresAuthorization(t *testing.T) {
	f := setup(t)
	other := testutil.Team(t, f.app, "Other")
	outsider := testutil.User(t, f.app, other, "admin@other.test", "admin")
	i := f.integration(t, nil)
	f.as(t, outsider).Post("/api/integrations.update", map[string]any{"id": i.Id}).Expect(t, http.StatusForbidden)
	f.as(t, f.member).Post("/api/integrations.update", map[string]any{"id": i.Id}).Expect(t, http.StatusForbidden)
}

func TestUpdateUnknownID(t *testing.T) {
	f := setup(t)
	f.as(t, f.admin).Post("/api/integrations.update", map[string]any{
		"id": "5e5c35b6-5d0b-4d6e-8b4c-9d6f6b6d7f00",
	}).Expect(t, http.StatusNotFound)
}

func TestUpdateEmbedSettings(t *testing.T) {
	for _, svc := range []string{"diagrams", "grist"} {
		t.Run(svc, func(t *testing.T) {
			f := setup(t)
			i := f.integration(t, map[string]any{"service": svc, "type": "embed", "settings": map[string]any{"url": "https://example.com"}})
			res := f.as(t, f.admin).Post("/api/integrations.update", map[string]any{
				"id": i.Id, "settings": map[string]any{"url": "https://foo.bar"},
			}).Expect(t, http.StatusOK)
			if s := res.Data()["settings"].(map[string]any); s["url"] != "https://foo.bar" {
				t.Fatalf("settings = %v", s)
			}
		})
	}
}

func TestCreateRejectsInvalidURL(t *testing.T) {
	f := setup(t)
	res := f.as(t, f.admin).Post("/api/integrations.create", map[string]any{
		"type": "embed", "service": "diagrams", "settings": map[string]any{"url": "not a url"},
	}).Expect(t, http.StatusBadRequest)
	if res.JSON["message"] != "url: Invalid URL" {
		t.Fatalf("message = %v", res.JSON["message"])
	}
}

func TestCreateAnalytics(t *testing.T) {
	f := setup(t)
	res := f.as(t, f.admin).Post("/api/integrations.create", map[string]any{
		"type": "analytics", "service": "google-analytics", "settings": map[string]any{"measurementId": "123"},
	}).Expect(t, http.StatusOK)
	d := res.Data()
	if d["type"] != "analytics" || d["service"] != "google-analytics" || d["settings"].(map[string]any)["measurementId"] != "123" {
		t.Fatalf("data = %v", d)
	}
	if !f.events.Has("integrations.create") {
		t.Fatalf("events = %v", f.events.All())
	}
}

func TestCreateGrist(t *testing.T) {
	f := setup(t)
	res := f.as(t, f.admin).Post("/api/integrations.create", map[string]any{
		"type": "embed", "service": "grist", "settings": map[string]any{"url": "https://grist.example.com"},
	}).Expect(t, http.StatusOK)
	if d := res.Data(); d["type"] != "embed" || d["settings"].(map[string]any)["url"] != "https://grist.example.com" {
		t.Fatalf("data = %v", d)
	}
}

func TestCreateRules(t *testing.T) {
	f := setup(t)
	body := map[string]any{"type": "embed", "service": "diagrams", "settings": map[string]any{"url": "https://example.com"}}
	// Members cannot create, and Slack is created by its OAuth flow only.
	f.as(t, f.member).Post("/api/integrations.create", body).Expect(t, http.StatusForbidden)
	f.as(t, f.admin).Post("/api/integrations.create", slackPost(f)).Expect(t, http.StatusBadRequest)
}

func TestDeleteAsMemberForbidden(t *testing.T) {
	f := setup(t)
	i := f.integration(t, map[string]any{"service": "diagrams", "type": "embed", "settings": map[string]any{"url": "https://example.com"}})
	f.as(t, f.member).Post("/api/integrations.delete", map[string]any{"id": i.Id}).Expect(t, http.StatusForbidden)
}

func TestDeleteWithoutID(t *testing.T) {
	f := setup(t)
	f.as(t, f.admin).Post("/api/integrations.delete", nil).Expect(t, http.StatusBadRequest)
}

func TestDeleteOwnLinkedAccount(t *testing.T) {
	f := setup(t)
	i := f.integration(t, map[string]any{"userId": f.member.Id, "type": "linkedAccount"})
	f.as(t, f.member).Post("/api/integrations.delete", map[string]any{"id": i.Id}).Expect(t, http.StatusOK)
}

func TestDeleteSoftDeletes(t *testing.T) {
	f := setup(t)
	i := f.integration(t, map[string]any{"service": "diagrams", "type": "embed", "settings": map[string]any{"url": "https://example.com"}})
	f.as(t, f.admin).Post("/api/integrations.delete", map[string]any{"id": i.Id}).Expect(t, http.StatusOK)
	if f.reload(t, i).GetDateTime("deletedAt").IsZero() {
		t.Fatal("deletedAt not set")
	}
	if !f.events.Has("integrations.delete") {
		t.Fatalf("events = %v", f.events.All())
	}
	// A deleted integration is gone from the API.
	f.as(t, f.admin).Post("/api/integrations.info", map[string]any{"id": i.Id}).Expect(t, http.StatusNotFound)
	if n := len(f.as(t, f.admin).Post("/api/integrations.list", nil).Expect(t, http.StatusOK).List()); n != 0 {
		t.Fatalf("listed %d", n)
	}
}

func TestListHidesPostWebhookURL(t *testing.T) {
	f := setup(t)
	f.integration(t, slackPost(f))
	items := f.as(t, f.admin).Post("/api/integrations.list", nil).Expect(t, http.StatusOK).List()
	if len(items) != 1 {
		t.Fatalf("listed %d", len(items))
	}
	s := items[0]["settings"].(map[string]any)
	if _, ok := s["url"]; ok || s["channel"] != "#general" {
		t.Fatalf("settings = %v", s)
	}
}

func TestListEmbedSettings(t *testing.T) {
	f := setup(t)
	f.integration(t, map[string]any{"userId": f.member.Id, "service": "diagrams", "type": "embed", "settings": map[string]any{"url": "https://example.com"}})
	items := f.as(t, f.member).Post("/api/integrations.list", nil).Expect(t, http.StatusOK).List()
	if len(items) != 1 || items[0]["settings"].(map[string]any)["url"] != "https://example.com" {
		t.Fatalf("items = %v", items)
	}
}

func TestListGuestsOnlySeeEmbeds(t *testing.T) {
	f := setup(t)
	f.integration(t, map[string]any{"service": "diagrams", "type": "embed", "settings": map[string]any{"url": "https://example.com"}})
	f.integration(t, slackPost(f))
	items := f.as(t, f.guest).Post("/api/integrations.list", nil).Expect(t, http.StatusOK).List()
	if len(items) != 1 || items[0]["type"] != "embed" || items[0]["settings"].(map[string]any)["url"] != "https://example.com" {
		t.Fatalf("items = %v", items)
	}
}

func TestListLinkedAccountsAreTheirOwners(t *testing.T) {
	f := setup(t)
	f.integration(t, map[string]any{"userId": f.member.Id, "service": "figma", "type": "linkedAccount", "settings": map[string]any{}})
	f.integration(t, map[string]any{"userId": f.admin.Id, "service": "figma", "type": "linkedAccount", "settings": map[string]any{}})
	f.integration(t, nil)
	res := f.as(t, f.member).Post("/api/integrations.list", map[string]any{"type": "linkedAccount"}).Expect(t, http.StatusOK)
	items := res.List()
	if len(items) != 1 || items[0]["userId"] != f.member.Id {
		t.Fatalf("items = %v", items)
	}
	if total := res.JSON["pagination"].(map[string]any)["total"]; total != float64(1) {
		t.Fatalf("total = %v", total)
	}
	f.as(t, f.member).Post("/api/integrations.list", map[string]any{"sort": "bogus"}).Expect(t, http.StatusBadRequest)
}

func TestListLeavesOutSettingsTypesDoNotExpose(t *testing.T) {
	f := setup(t)
	f.integration(t, map[string]any{"type": "command"})
	items := f.as(t, f.admin).Post("/api/integrations.list", nil).Expect(t, http.StatusOK).List()
	if len(items) != 1 {
		t.Fatalf("listed %d", len(items))
	}
	if s, ok := items[0]["settings"]; ok {
		t.Fatalf("settings = %v, want no key as Node's undefined", s)
	}
}

func TestListSortsNullsLikePostgres(t *testing.T) {
	f := setup(t)
	c := testutil.Save(t, f.app, "collections", map[string]any{
		"name": "Open", "permission": "read_write", "teamId": f.team.Id, "createdById": f.admin.Id, "urlId": "open000001",
	})
	none := f.integration(t, map[string]any{"service": "diagrams", "type": "embed", "settings": map[string]any{"url": "https://example.com"}})
	with := f.integration(t, map[string]any{"outlineCollectionId": c.Id})
	for direction, first := range map[string]string{"ASC": with.Id, "DESC": none.Id} {
		items := f.as(t, f.admin).Post("/api/integrations.list", map[string]any{
			"sort": "collectionId", "direction": direction,
		}).Expect(t, http.StatusOK).List()
		if len(items) != 2 || items[0]["id"] != first {
			t.Fatalf("%s: items = %v", direction, items)
		}
	}
}

func TestInfoLinkedAccount(t *testing.T) {
	f := setup(t)
	i := f.integration(t, map[string]any{"userId": f.member.Id, "service": "figma", "type": "linkedAccount", "settings": map[string]any{}})
	res := f.as(t, f.member).Post("/api/integrations.info", map[string]any{"id": i.Id}).Expect(t, http.StatusOK)
	if s, ok := res.Data()["settings"].(map[string]any); !ok || len(s) != 0 {
		t.Fatalf("settings = %v", res.Data()["settings"])
	}
	// Not even an admin reads another user's linked account.
	f.as(t, f.admin).Post("/api/integrations.info", map[string]any{"id": i.Id}).Expect(t, http.StatusForbidden)
}

func TestInfoGuestCannotReadWorkspaceIntegrations(t *testing.T) {
	f := setup(t)
	i := f.integration(t, slackPost(f))
	f.as(t, f.guest).Post("/api/integrations.info", map[string]any{"id": i.Id}).Expect(t, http.StatusForbidden)
	res := f.as(t, f.member).Post("/api/integrations.info", map[string]any{"id": i.Id}).Expect(t, http.StatusOK)
	p := res.JSON["policies"].([]any)[0].(map[string]any)["abilities"].(map[string]any)
	if p["read"] != true || p["update"] != false || p["delete"] != false {
		t.Fatalf("abilities = %v", p)
	}
}
