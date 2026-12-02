package integrations_test

// Mirrors server/queues/processors/IntegrationDeletedProcessor.ts, which has
// no Node tests.

import (
	"context"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func TestDeletedIntegrationIsDestroyedWithItsAuthentication(t *testing.T) {
	app := testutil.App(t)
	q := jobs.New(app, jobs.Config{})
	var uninstalled []string
	integrations.RegisterTasks(q, func(_ context.Context, _ core.App, i *core.Record) error {
		uninstalled = append(uninstalled, i.Id)
		return nil
	})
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
