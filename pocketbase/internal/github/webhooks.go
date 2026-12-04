package github

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
)

// webhookProps are the props of GitHubWebhookTask: the delivery's
// headers that are read, and its payload.
type webhookProps struct {
	Event    string          `json:"event"`
	HookID   string          `json:"hookId"`
	Delivery string          `json:"delivery"`
	Payload  json.RawMessage `json:"payload"`
}

// JobKey de-duplicates a delivery GitHub sends again.
func (p webhookProps) JobKey() string {
	if p.Delivery == "" {
		return ""
	}
	return "github-webhook:" + p.Delivery
}

// webhookEvents are the events GitHubWebhookTask acts on.
var webhookEvents = []string{"installation", "installation_repositories", "repository"}

// receiveWebhook is github.webhooks: a signed delivery is handled by
// GitHubWebhookTask. Deliveries of other events, which the task ignores,
// are not queued.
func (p *Plugin) receiveWebhook(e *core.RequestEvent) error {
	h := e.Request.Header
	if !slices.Contains(webhookEvents, h.Get("X-GitHub-Event")) {
		return e.NoContent(http.StatusAccepted)
	}
	raw, err := integrations.WebhookBody(e)
	if err != nil {
		return api.InvalidRequestError("could not read the request body")
	}
	if body := bytes.TrimSpace(raw); len(body) == 0 || body[0] != '{' || !json.Valid(body) {
		return api.InvalidRequestError("request body must be a JSON object")
	}
	err = p.webhook.Schedule(e.App, webhookProps{
		Event: h.Get("X-GitHub-Event"), HookID: h.Get("X-GitHub-Hook-ID"), Delivery: h.Get("X-GitHub-Delivery"), Payload: raw,
	})
	if err != nil {
		return err
	}
	return e.NoContent(http.StatusAccepted)
}

// webhookPayload is the part of the payloads the webhook task reads.
type webhookPayload struct {
	Action       string `json:"action"`
	Installation *struct {
		ID      int64    `json:"id"`
		Account *account `json:"account"`
	} `json:"installation"`
	RepositoriesAdded   []repository `json:"repositories_added"`
	RepositoriesRemoved []repository `json:"repositories_removed"`
	Repository          *repository  `json:"repository"`
}

// handleWebhook is GitHubIssueProvider.handleWebhook: it keeps the issue
// sources and scopes of the installation's integration up to date.
func (p *Plugin) handleWebhook(ctx context.Context, app core.App, props webhookProps) error {
	var payload webhookPayload
	if err := json.Unmarshal(props.Payload, &payload); err != nil {
		return err
	}
	if props.Event == "" || payload.Action == "" {
		app.Logger().Warn("Received GitHub webhook without event name or action", "hookId", props.HookID, "eventName", props.Event, "action", payload.Action)
		return nil
	}
	switch props.Event {
	case "installation":
		if payload.Action == "new_permissions_accepted" && payload.Installation != nil {
			return p.permissionsAccepted(ctx, app, payload.Installation.ID)
		}
	case "installation_repositories":
		return p.repositoriesChanged(app, payload)
	case "repository":
		if payload.Action == "renamed" {
			return p.repositoryRenamed(app, payload, props.HookID)
		}
	}
	return nil
}

// permissionsAccepted refreshes the sources and scopes of an installation
// whose new permissions were accepted.
func (p *Plugin) permissionsAccepted(ctx context.Context, app core.App, id int64) error {
	integration, err := findByInstallation(app, id)
	if err != nil {
		return err
	}
	if integration == nil {
		app.Logger().Warn("GitHub installation new_permissions_accepted event without integration", "installationId", id)
		return nil
	}
	// An installation token keeps the permissions it was issued with, so a
	// new one is needed to use the permissions just accepted.
	p.gh.forgetInstallationToken(id)
	sources, err := p.fetchSources(ctx, app, integration)
	if err != nil {
		return err
	}
	var inst struct {
		Permissions map[string]string `json:"permissions"`
	}
	if err := p.gh.asApp(ctx, http.MethodGet, "/app/installations/"+strconv.FormatInt(id, 10), &inst); err != nil {
		return err
	}
	return app.RunInTransaction(func(tx core.App) error {
		authn, err := tx.FindRecordById(integrations.AuthenticationsCollection, integration.GetString("authenticationId"))
		if errors.Is(err, sql.ErrNoRows) {
			app.Logger().Warn("GitHub integration without authentication", "integrationId", integration.Id)
			return nil
		}
		if err != nil {
			return err
		}
		authn.Set("scopes", scopes(inst.Permissions))
		if err := tx.Save(authn); err != nil {
			return err
		}
		return integrations.UpdateIssueSources(tx, integration.Id, func([]integrations.IssueSource) []integrations.IssueSource { return sources })
	})
}

// repositoriesChanged adds or removes the repositories the installation
// was given or lost.
func (p *Plugin) repositoriesChanged(app core.App, payload webhookPayload) error {
	if payload.Installation == nil {
		return nil
	}
	id := payload.Installation.ID

	// Only user and organization accounts own repositories.
	owner := payload.Installation.Account
	if owner == nil || owner.Login == "" {
		app.Logger().Warn("GitHub installation_repositories event without user or organization account", "installationId", id)
		return nil
	}
	integration, err := findByInstallation(app, id)
	if err != nil {
		return err
	}
	if integration == nil {
		app.Logger().Warn("GitHub installation_repositories event without integration", "installationId", id)
		return nil
	}
	return integrations.UpdateIssueSources(app, integration.Id, func(sources []integrations.IssueSource) []integrations.IssueSource {
		if payload.Action == "added" {
			// A repository the sources already list, such as one cached
			// while this delivery waited, is not added twice.
			for _, r := range payload.RepositoriesAdded {
				s := r.source(*owner)
				if !slices.ContainsFunc(sources, func(o integrations.IssueSource) bool { return o.ID == s.ID }) {
					sources = append(sources, s)
				}
			}
			return sources
		}
		removed := map[string]bool{}
		for _, r := range payload.RepositoriesRemoved {
			removed[strconv.FormatInt(r.ID, 10)] = true
		}
		return slices.DeleteFunc(sources, func(s integrations.IssueSource) bool { return removed[s.ID] })
	})
}

// repositoryRenamed renames the issue source of a renamed repository.
func (p *Plugin) repositoryRenamed(app core.App, payload webhookPayload, hookID string) error {
	if payload.Installation == nil || payload.Installation.ID == 0 {
		app.Logger().Warn("GitHub repository renamed event without installation ID", "hookId", hookID)
		return nil
	}
	if payload.Repository == nil {
		return nil
	}
	integration, err := findByInstallation(app, payload.Installation.ID)
	if err != nil {
		return err
	}
	if integration == nil {
		app.Logger().Warn("GitHub repository renamed event without integration", "installationId", payload.Installation.ID)
		return nil
	}
	repoID := strconv.FormatInt(payload.Repository.ID, 10)
	return integrations.UpdateIssueSources(app, integration.Id, func(sources []integrations.IssueSource) []integrations.IssueSource {
		for i := range sources {
			if sources[i].ID == repoID {
				sources[i].Name = payload.Repository.Name
			}
		}
		return sources
	})
}
