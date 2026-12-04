package integrations_test

// Mirrors server/queues/processors/IntegrationDeletedProcessor.ts, which has
// no Node tests.

import (
	"context"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func TestDeletedIntegrationIsDestroyedWithItsAuthentication(t *testing.T) {
	app := testutil.App(t)
	q := jobs.New(app, jobs.Config{})
	var uninstalled []string
	integrations.RegisterTasks(q, nil, &integrations.Plugin{Service: "slack", Uninstall: func(_ context.Context, _ core.App, i *core.Record) error {
		uninstalled = append(uninstalled, i.Id)
		return nil
	}})
	team := testutil.Team(t, app, "Acme")
	authn := testutil.Save(t, app, "authentications", map[string]any{"service": "slack", "teamId": team.Id, "token": "secret"})
	i := testutil.Save(t, app, integrations.Collection, map[string]any{
		"service": "slack", "type": "command", "teamId": team.Id, "authenticationId": authn.Id, "deletedAt": time.Now(),
	})
	kept := testutil.Save(t, app, integrations.Collection, map[string]any{"service": "slack", "type": "command", "teamId": team.Id})

	if err := q.Publish(app, events.Event{Name: "integrations.delete", ModelID: i.Id, TeamID: team.Id}); err != nil {
		t.Fatal(err)
	}
	if err := q.Start(); err != nil {
		t.Fatal(err)
	}
	defer q.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := app.FindRecordById(integrations.Collection, i.Id); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the integration was not destroyed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := app.FindRecordById("authentications", authn.Id); err == nil {
		t.Fatal("expected the authentication destroyed")
	}
	if _, err := app.FindRecordById(integrations.Collection, kept.Id); err != nil {
		t.Fatal("expected other integrations kept")
	}
	if len(uninstalled) != 1 || uninstalled[0] != i.Id {
		t.Fatalf("expected the uninstall hook to run once, got %v", uninstalled)
	}
}

// Mirrors IntegrationCreatedProcessor and CacheIssueSourcesTask, which have
// no Node tests: a new embed integration gets its plugin's issue sources.
func TestCreatedIntegrationCachesIssueSources(t *testing.T) {
	app := testutil.App(t)
	q := jobs.New(app, jobs.Config{})
	integrations.RegisterTasks(q, &integrations.Plugin{
		Service: "github",
		FetchSources: func(_ context.Context, _ core.App, i *core.Record) ([]integrations.IssueSource, error) {
			return []integrations.IssueSource{{ID: "1", Name: "api", Owner: integrations.Owner{ID: "2", Name: "acme"}, Service: "github"}}, nil
		},
	})
	team := testutil.Team(t, app, "Acme")
	embed := testutil.Save(t, app, integrations.Collection, map[string]any{"service": "github", "type": "embed", "teamId": team.Id})
	other := testutil.Save(t, app, integrations.Collection, map[string]any{"service": "slack", "type": "command", "teamId": team.Id})
	for _, i := range []*core.Record{embed, other} {
		if err := q.Publish(app, events.Event{Name: "integrations.create", ModelID: i.Id, TeamID: team.Id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.Start(); err != nil {
		t.Fatal(err)
	}
	defer q.Stop()
	want := `[{"id":"1","name":"api","owner":{"id":"2","name":"acme"},"service":"github"}]`
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec, err := app.FindRecordById(integrations.Collection, embed.Id)
		if err != nil {
			t.Fatal(err)
		}
		if rec.GetString("issueSources") == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("issue sources = %s", rec.GetString("issueSources"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if rec, _ := app.FindRecordById(integrations.Collection, other.Id); rec.GetString("issueSources") != "" && rec.GetString("issueSources") != "null" {
		t.Errorf("a command integration got sources %s", rec.GetString("issueSources"))
	}
}

// An authentication saved without a token, as an app installation's, has
// the empty token, and its secrets are never kept in plain text.
func TestSaveAuthentication(t *testing.T) {
	const secretKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	type secret string
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	empty, err := integrations.SaveAuthentication(app, secretKey, map[string]any{"service": "github", "teamId": team.Id, "token": ""})
	if err != nil {
		t.Fatal(err)
	}
	if token, err := integrations.AuthenticationToken(app, secretKey, empty.Id); err != nil || token != "" {
		t.Errorf("empty token %q, %v", token, err)
	}
	typed, err := integrations.SaveAuthentication(app, secretKey, map[string]any{"service": "slack", "teamId": team.Id, "token": secret("xoxb")})
	if err != nil {
		t.Fatal(err)
	}
	if stored := typed.GetString("token"); stored == "" || stored == "xoxb" {
		t.Errorf("stored token %q", stored)
	}
	if token, err := integrations.AuthenticationToken(app, secretKey, typed.Id); err != nil || token != "xoxb" {
		t.Errorf("token %q, %v", token, err)
	}
}
