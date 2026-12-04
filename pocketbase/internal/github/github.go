// Package github ports the GitHub plugin (plugins/github/server): a team
// admin installs the GitHub app on an account (github.callback), the app's
// webhooks keep the installation's repositories up to date
// (github.webhooks), and removing the integration uninstalls the app.
//
// The plugin is on only when GITHUB_CLIENT_ID, GITHUB_CLIENT_SECRET,
// GITHUB_APP_NAME, GITHUB_APP_ID and GITHUB_APP_PRIVATE_KEY are set, as in
// the Node server.
package github

import (
	"cmp"
	"context"
	"crypto/rsa"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/golang-jwt/jwt/v5"

	"github.com/milesibastos/outline/pocketbase/internal/env"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Service is the integrations' service (IntegrationService.GitHub).
const Service = "github"

// Config configures the plugin (plugins/github/server/env.ts).
type Config struct {
	// ClientID and ClientSecret are the GitHub app's OAuth credentials
	// (GITHUB_CLIENT_ID and GITHUB_CLIENT_SECRET).
	ClientID, ClientSecret string

	// AppName, AppID and PrivateKey identify the GitHub app
	// (GITHUB_APP_NAME, GITHUB_APP_ID, and GITHUB_APP_PRIVATE_KEY, a
	// base64-encoded PEM key).
	AppName, AppID, PrivateKey string

	// WebhookSecret signs the app's webhooks (GITHUB_WEBHOOK_SECRET).
	// Without it every webhook is refused.
	WebhookSecret string

	// APIURL and WebURL are GitHub's API and site, for tests.
	APIURL, WebURL string

	// Client calls GitHub.
	Client *http.Client
}

// ConfigFromEnv reads the Node server's environment variables.
func ConfigFromEnv() Config {
	return Config{
		ClientID:      env.Get("GITHUB_CLIENT_ID"),
		ClientSecret:  env.Get("GITHUB_CLIENT_SECRET"),
		AppName:       env.Get("GITHUB_APP_NAME"),
		AppID:         env.Get("GITHUB_APP_ID"),
		PrivateKey:    env.Get("GITHUB_APP_PRIVATE_KEY"),
		WebhookSecret: env.Get("GITHUB_WEBHOOK_SECRET"),
	}
}

// Enabled reports whether the plugin is configured.
func (c Config) Enabled() bool {
	return c.ClientID != "" && c.ClientSecret != "" && c.AppName != "" && c.AppID != "" && c.PrivateKey != ""
}

// Plugin is the GitHub plugin: its routes, webhook task and hooks.
type Plugin struct {
	cfg  Config
	deps service.Deps
	gh   *client

	// webhook handles a webhook delivery (GitHubWebhookTask).
	webhook jobs.Task[webhookProps]
}

// Register binds the routes and the webhook task when the plugin is
// configured, and returns the plugin, or nil when it is off. deps must
// already have its defaults applied.
func Register(app core.App, deps service.Deps, q *jobs.Queue, cfg Config) (*Plugin, error) {
	if !cfg.Enabled() {
		return nil, nil
	}
	return newPlugin(app, deps, q, cfg)
}

// Integrations is what the integration processors need of the plugin: its
// uninstall hook and issue sources. It is nil when the plugin is off.
func (p *Plugin) Integrations() *integrations.Plugin {
	if p == nil {
		return nil
	}
	return &integrations.Plugin{Service: Service, Uninstall: p.uninstall, FetchSources: p.fetchSources}
}

// UnfurlProvider unfurls GitHub issues, pull requests and projects. It is
// nil when the plugin is off.
func (p *Plugin) UnfurlProvider() *links.UnfurlProvider {
	if p == nil {
		return nil
	}
	return &links.UnfurlProvider{Name: "GitHub", Unfurl: p.unfurl, CacheExpiry: time.Minute}
}

func newPlugin(app core.App, deps service.Deps, q *jobs.Queue, cfg Config) (*Plugin, error) {
	key, err := parsePrivateKey(cfg.PrivateKey)
	if err != nil {
		return nil, err
	}
	httpClient := cfg.Client
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	p := &Plugin{cfg: cfg, deps: deps, gh: &client{
		appID:        cfg.AppID,
		key:          key,
		clientID:     cfg.ClientID,
		clientSecret: cfg.ClientSecret,
		apiURL:       strings.TrimRight(cmp.Or(cfg.APIURL, "https://api.github.com"), "/"),
		webURL:       strings.TrimRight(cmp.Or(cfg.WebURL, "https://github.com"), "/"),
		http:         httpClient,
	}}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		p.bindRoutes(se)
		return se.Next()
	})
	p.webhook = jobs.Define(q, "GitHubWebhookTask", jobs.TaskOptions{}, p.handleWebhook)
	return p, nil
}

// parsePrivateKey decodes GITHUB_APP_PRIVATE_KEY: a PEM key, base64
// encoded.
func parsePrivateKey(encoded string) (*rsa.PrivateKey, error) {
	pem, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, fmt.Errorf("GITHUB_APP_PRIVATE_KEY is not base64: %w", err)
	}
	key, err := jwt.ParseRSAPrivateKeyFromPEM(pem)
	if err != nil {
		return nil, fmt.Errorf("GITHUB_APP_PRIVATE_KEY: %w", err)
	}
	return key, nil
}

// installationID is the id of the integration's app installation
// (settings.github.installation.id), or 0.
func installationID(integration *core.Record) int64 {
	var s struct {
		GitHub struct {
			Installation struct {
				ID int64 `json:"id"`
			} `json:"installation"`
		} `json:"github"`
	}
	_ = integration.UnmarshalJSONField("settings", &s)
	return s.GitHub.Installation.ID
}

// findByInstallation is the GitHub integration of the app installation, or
// nil when there is none.
func findByInstallation(app core.App, id int64) (*core.Record, error) {
	rec := &core.Record{}
	err := app.RecordQuery(integrations.Collection).
		AndWhere(dbx.HashExp{"service": Service, "deletedAt": ""}).
		AndWhere(dbx.NewExp("json_extract([[settings]], '$.github.installation.id') = {:id}", dbx.Params{"id": id})).
		Limit(1).One(rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

// uninstall is the plugin's uninstall hook: it removes the app from the
// account it was installed on. An installation GitHub no longer knows,
// such as one uninstalled on GitHub first, is already gone, so the
// integration can still be destroyed.
func (p *Plugin) uninstall(ctx context.Context, _ core.App, integration *core.Record) error {
	id := installationID(integration)
	if id == 0 {
		return nil
	}
	err := p.gh.asApp(ctx, http.MethodDelete, "/app/installations/"+strconv.FormatInt(id, 10), nil)
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return nil
	}
	return err
}

// account is a GitHub user or organization.
type account struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	AvatarURL string `json:"avatar_url"`
}

// repository is the part of a repository the issue sources keep.
type repository struct {
	ID    int64   `json:"id"`
	Name  string  `json:"name"`
	Owner account `json:"owner"`
}

// source is the repository as an issue source of the owner.
func (r repository) source(owner account) integrations.IssueSource {
	return integrations.IssueSource{
		ID:      strconv.FormatInt(r.ID, 10),
		Name:    r.Name,
		Owner:   integrations.Owner{ID: strconv.FormatInt(owner.ID, 10), Name: owner.Login},
		Service: Service,
	}
}

// fetchSources is GitHubIssueProvider.fetchSources: the repositories the
// installation can reach.
func (p *Plugin) fetchSources(ctx context.Context, _ core.App, integration *core.Record) ([]integrations.IssueSource, error) {
	id := installationID(integration)
	token, err := p.gh.installationToken(ctx, id)
	if err != nil {
		return nil, err
	}
	sources := []integrations.IssueSource{}
	err = p.gh.paginate(ctx, "/installation/repositories", token, func(raw json.RawMessage) (int, error) {
		var page struct {
			Repositories []repository `json:"repositories"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return 0, err
		}
		for _, r := range page.Repositories {
			sources = append(sources, r.source(r.Owner))
		}
		return len(page.Repositories), nil
	})
	return sources, err
}

// scopes lists an installation's permissions as name:access.
func scopes(permissions map[string]string) []string {
	out := make([]string, 0, len(permissions))
	for name, access := range permissions {
		out = append(out, name+":"+access)
	}
	sort.Strings(out)
	return out
}
