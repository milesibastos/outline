// Package gitlab ports the GitLab plugin (plugins/gitlab/server): a team
// admin connects gitlab.com, or a self-hosted instance with its own OAuth
// app (gitlab.connect, gitlab.callback), the projects they maintain become
// issue sources that system hooks keep up to date (gitlab.webhooks), and
// links to issues, epics, merge requests and projects unfurl.
//
// The plugin is always on. gitlab.com needs GITLAB_CLIENT_ID and
// GITLAB_CLIENT_SECRET; a self-hosted instance brings its own.
package gitlab

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Service is the integrations' service (IntegrationService.GitLab).
const Service = "gitlab"

// Config configures the plugin (plugins/gitlab/server/env.ts).
type Config struct {
	// ClientID and ClientSecret are the OAuth app on gitlab.com
	// (GITLAB_CLIENT_ID and GITLAB_CLIENT_SECRET). The secret also checks
	// gitlab.com's system hooks.
	ClientID, ClientSecret string

	// DefaultURL is gitlab.com, for tests.
	DefaultURL string

	// Client calls GitLab. By default it is the Node server's fetch, which
	// refuses private addresses, with a ten second timeout.
	Client *http.Client
}

// ConfigFromEnv reads the Node server's environment variables.
func ConfigFromEnv() Config {
	return Config{ClientID: os.Getenv("GITLAB_CLIENT_ID"), ClientSecret: os.Getenv("GITLAB_CLIENT_SECRET")}
}

// Plugin is the GitLab plugin: its routes, webhook task and hooks.
type Plugin struct {
	cfg  Config
	deps service.Deps
	gl   *client

	// webhook handles a system hook (GitLabWebhookTask).
	webhook jobs.Task[webhookProps]
}

// Register binds the routes and the webhook task. deps must already have
// its defaults applied.
func Register(app core.App, deps service.Deps, q *jobs.Queue, cfg Config) *Plugin {
	httpClient := cfg.Client
	if httpClient == nil {
		httpClient = fetch.NewClient(fetch.Options{Timeout: 10 * time.Second})
	}
	p := &Plugin{cfg: cfg, deps: deps, gl: &client{
		http:       httpClient,
		defaultURL: strings.TrimRight(cmp.Or(cfg.DefaultURL, defaultURL), "/"),
	}}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		p.bindRoutes(se)
		return se.Next()
	})
	p.webhook = jobs.Define(q, "GitLabWebhookTask", jobs.TaskOptions{}, p.handleWebhook)
	return p
}

// Integrations gives the integration processors the plugin's issue
// sources (GitLabIssueProvider).
func (p *Plugin) Integrations() *integrations.Plugin {
	return &integrations.Plugin{Service: Service, FetchSources: p.fetchSources}
}

// UnfurlProvider unfurls GitLab issues, epics, merge requests and projects.
func (p *Plugin) UnfurlProvider() *links.UnfurlProvider {
	return &links.UnfurlProvider{Name: "GitLab", Unfurl: p.unfurl, CacheExpiry: time.Minute}
}

// settings is settings.gitlab of an integration (GitLabSettingsSchema).
type settings struct {
	URL          string        `json:"url,omitempty"`
	Installation *installation `json:"installation,omitempty"`
}

// installation is the GitLab account an integration connects.
type installation struct {
	ID      int64   `json:"id"`
	Account account `json:"account"`
}

type account struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatarUrl"`
}

// instanceURL is the URL of the self-hosted instance the integration
// connects, or empty for gitlab.com.
func instanceURL(integration *core.Record) string {
	var s struct {
		GitLab settings `json:"gitlab"`
	}
	_ = integration.UnmarshalJSONField("settings", &s)
	return s.GitLab.URL
}

// authentication reads the integration's decrypted authentication, or nil
// when it has none.
func (p *Plugin) authentication(app core.App, integration *core.Record) (*integrations.Authentication, error) {
	id := integration.GetString("authenticationId")
	if id == "" {
		return nil, nil
	}
	rec, err := app.FindRecordById(integrations.AuthenticationsCollection, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return integrations.LoadAuthentication(rec, p.deps.SecretKey)
}

// fetchSources is GitLabIssueProvider.fetchSources: the projects the user
// who connected the integration maintains. A failure is logged and leaves
// no sources, as in Node.
//
// The projects are read from the integration's own instance, where Node
// reads them from the first GitLab integration of the team.
func (p *Plugin) fetchSources(ctx context.Context, app core.App, integration *core.Record) ([]integrations.IssueSource, error) {
	authn, err := p.authentication(app, integration)
	if err != nil {
		return nil, err
	}
	if authn == nil {
		app.Logger().Warn("GitLab integration without authentication")
		return []integrations.IssueSource{}, nil
	}
	projects, err := p.gl.projects(ctx, instanceURL(integration), authn.Token)
	if err != nil {
		app.Logger().Warn("Failed to fetch projects from GitLab", "error", err)
		return []integrations.IssueSource{}, nil
	}
	sources := make([]integrations.IssueSource, len(projects))
	for i, pr := range projects {
		sources[i] = integrations.IssueSource{
			ID:      itoa(pr.ID),
			Name:    pr.Name,
			Owner:   integrations.Owner{ID: itoa(pr.Namespace.ID), Name: pr.Namespace.FullPath},
			Service: Service,
		}
	}
	return sources, nil
}

// query selects the GitLab integrations of the team, or of every team
// when it is empty, that are not deleted.
func query(app core.App, teamID string) *dbx.SelectQuery {
	q := app.RecordQuery(integrations.Collection).AndWhere(dbx.HashExp{"service": Service, "deletedAt": ""})
	if teamID != "" {
		q.AndWhere(dbx.HashExp{"teamId": teamID})
	}
	return q
}

// find is the GitLab integrations of the team, or of every team when it is
// empty, that match where.
func find(app core.App, teamID string, where dbx.Expression) ([]*core.Record, error) {
	var list []*core.Record
	return list, query(app, teamID).AndWhere(where).All(&list)
}

// findOne is the first of them, or nil.
func findOne(app core.App, teamID string, where dbx.Expression) (*core.Record, error) {
	rec := &core.Record{}
	err := query(app, teamID).AndWhere(where).Limit(1).One(rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

// onInstance matches integrations with the self-hosted instance.
func onInstance(instance string) dbx.Expression {
	return dbx.NewExp("json_extract([[settings]], '$.gitlab.url') = {:instance}", dbx.Params{"instance": instance})
}

// ofInstance matches integrations with the instance, or with gitlab.com
// when it is empty or gitlab.com, whose integrations have no URL or
// gitlab.com's.
func ofInstance(instance string) dbx.Expression {
	if instance != "" && instance != defaultURL {
		return onInstance(instance)
	}
	return dbx.NewExp("COALESCE(json_extract([[settings]], '$.gitlab.url'), '') IN ('', {:gitlabCom})", dbx.Params{"gitlabCom": defaultURL})
}

// authenticated matches integrations whose authentication exists.
var authenticated = dbx.NewExp("[[authenticationId]] IN (SELECT [[id]] FROM {{" + integrations.AuthenticationsCollection + "}})")

// unfurl is GitLab.unfurl: a resource of the instance of the first of the
// team's integrations whose URL it is on, read with that integration's
// token, refreshed when it is about to expire.
func (p *Plugin) unfurl(ctx context.Context, app core.App, raw string, actor *policy.Actor) (links.Unfurl, error) {
	if actor == nil {
		return nil, nil
	}
	list, err := find(app, actor.TeamID(), authenticated)
	if err != nil {
		return nil, err
	}
	var (
		r           *resource
		integration *core.Record
		instance    string
	)
	for _, rec := range list {
		instance = instanceURL(rec)
		if r = parseURL(raw, instance); r != nil {
			integration = rec
			break
		}
	}
	if r == nil {
		return nil, nil
	}
	authn, err := p.authentication(app, integration)
	if err != nil || authn == nil {
		return nil, err
	}
	token := integrations.RefreshTokenIfNeeded(ctx, app, p.deps.SecretKey, authn, func(ctx context.Context, refreshToken string) (*integrations.TokenResponse, error) {
		return p.gl.requestToken(ctx, instance, map[string]string{
			"refresh_token": refreshToken,
			"client_id":     cmp.Or(authn.ClientID, p.cfg.ClientID),
			"client_secret": cmp.Or(authn.ClientSecret, p.cfg.ClientSecret),
			"grant_type":    "refresh_token",
			"redirect_uri":  p.deps.Auth.URL + callbackPath,
		})
	})
	unfurl, err := p.read(ctx, instance, token, r)
	if err != nil {
		app.Logger().Warn("Failed to fetch resource from GitLab", "error", err)
		return nil, &links.UnfurlError{Message: err.Error()}
	}
	return unfurl, nil
}

// read reads the resource and presents it as an unfurl.
func (p *Plugin) read(ctx context.Context, instance, token string, r *resource) (links.Unfurl, error) {
	switch {
	case r.Scope == scopeGroup:
		epic, err := p.gl.epic(ctx, instance, token, r.Owner, r.ID)
		if err != nil {
			return nil, err
		}
		return issueUnfurl(epic), nil
	case r.Type == present.UnfurlTypeIssue:
		issue, err := p.gl.issue(ctx, instance, token, r.Owner+"/"+r.Repo, r.ID)
		if err != nil {
			return nil, err
		}
		return issueUnfurl(issue), nil
	case r.Type == present.UnfurlTypePR:
		mr, err := p.gl.mergeRequest(ctx, instance, token, r.Owner+"/"+r.Repo, r.ID)
		if err != nil {
			return nil, err
		}
		return mergeRequestUnfurl(mr), nil
	default:
		project, stats, err := p.gl.project(ctx, instance, token, r.Owner+"/"+r.Repo)
		if err != nil {
			return nil, err
		}
		return projectUnfurl(project, stats), nil
	}
}
