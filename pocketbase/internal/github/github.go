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
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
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
		ClientID:      os.Getenv("GITHUB_CLIENT_ID"),
		ClientSecret:  os.Getenv("GITHUB_CLIENT_SECRET"),
		AppName:       os.Getenv("GITHUB_APP_NAME"),
		AppID:         os.Getenv("GITHUB_APP_ID"),
		PrivateKey:    os.Getenv("GITHUB_APP_PRIVATE_KEY"),
		WebhookSecret: os.Getenv("GITHUB_WEBHOOK_SECRET"),
	}
}

// Enabled reports whether the plugin is configured.
func (c Config) Enabled() bool {
	return c.ClientID != "" && c.ClientSecret != "" && c.AppName != "" && c.AppID != "" && c.PrivateKey != ""
}

// plugin holds what the routes and tasks share.
type plugin struct {
	cfg  Config
	deps service.Deps
	gh   *client

	// webhook handles a webhook delivery (GitHubWebhookTask).
	webhook jobs.Task[webhookProps]
}

// Register binds the routes and the webhook task when the plugin is
// configured, and returns what the integration processors need of it, or
// nil when it is off. deps must already have its defaults applied.
func Register(app core.App, deps service.Deps, q *jobs.Queue, cfg Config) (*integrations.Plugin, error) {
	if !cfg.Enabled() {
		return nil, nil
	}
	p, err := newPlugin(app, deps, q, cfg)
	if err != nil {
		return nil, err
	}
	return &integrations.Plugin{Service: Service, Uninstall: p.uninstall, FetchSources: p.fetchSources}, nil
}

func newPlugin(app core.App, deps service.Deps, q *jobs.Queue, cfg Config) (*plugin, error) {
	key, err := parsePrivateKey(cfg.PrivateKey)
	if err != nil {
		return nil, err
	}
	httpClient := cfg.Client
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	p := &plugin{cfg: cfg, deps: deps, gh: &client{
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

// settings is the github key of an integration's settings.
type settings struct {
	Installation struct {
		ID      int64 `json:"id"`
		Account struct {
			ID        int64  `json:"id"`
			Name      string `json:"name"`
			AvatarURL string `json:"avatarUrl"`
		} `json:"account"`
	} `json:"installation"`
}

// installationID is the id of the integration's app installation, or 0.
func installationID(integration *core.Record) int64 {
	var s struct {
		GitHub *settings `json:"github"`
	}
	if err := integration.UnmarshalJSONField("settings", &s); err != nil || s.GitHub == nil {
		return 0
	}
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
// account it was installed on.
func (p *plugin) uninstall(ctx context.Context, _ core.App, integration *core.Record) error {
	id := installationID(integration)
	if id == 0 {
		return nil
	}
	return p.gh.asApp(ctx, http.MethodDelete, "/app/installations/"+strconv.FormatInt(id, 10), nil)
}

// repository is the part of a repository the issue sources keep.
type repository struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Owner struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	} `json:"owner"`
}

func (r repository) source(ownerID int64, owner string) integrations.IssueSource {
	return integrations.IssueSource{
		ID:      strconv.FormatInt(r.ID, 10),
		Name:    r.Name,
		Owner:   integrations.Owner{ID: strconv.FormatInt(ownerID, 10), Name: owner},
		Service: Service,
	}
}

// fetchSources is GitHubIssueProvider.fetchSources: the repositories the
// installation can reach.
func (p *plugin) fetchSources(ctx context.Context, _ core.App, integration *core.Record) ([]integrations.IssueSource, error) {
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
			sources = append(sources, r.source(r.Owner.ID, r.Owner.Login))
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
