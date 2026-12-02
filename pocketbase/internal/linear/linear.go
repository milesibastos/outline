// Package linear ports the Linear plugin (plugins/linear/server): a team
// admin connects a Linear workspace (linear.callback, after the web app
// sends them to Linear's consent screen), and links to its issues and
// projects unfurl. Deleting the integration revokes its token.
//
// The plugin is on when LINEAR_CLIENT_ID and LINEAR_CLIENT_SECRET are set.
// Linear's mention rule for pasted links stays in the sidecar's editor.
package linear

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Service is the integrations' service (IntegrationService.Linear).
const Service = "linear"

// Config configures the plugin (plugins/linear/server/env.ts).
type Config struct {
	// ClientID and ClientSecret are the Linear OAuth app
	// (LINEAR_CLIENT_ID and LINEAR_CLIENT_SECRET).
	ClientID, ClientSecret string

	// APIURL is api.linear.app, for tests.
	APIURL string

	// Client calls Linear. By default it is the Node server's fetch, which
	// refuses private addresses, with a ten second timeout.
	Client *http.Client

	// Translator translates the unknown author of an issue.
	Translator *mail.Translator
}

// ConfigFromEnv reads the Node server's environment variables.
func ConfigFromEnv() Config {
	return Config{ClientID: os.Getenv("LINEAR_CLIENT_ID"), ClientSecret: os.Getenv("LINEAR_CLIENT_SECRET"), Translator: mail.TranslatorFromEnv()}
}

// Plugin is the Linear plugin: its route and hooks.
type Plugin struct {
	cfg  Config
	deps service.Deps
	api  integrations.APIClient
}

// Register binds the callback, or returns nil when the plugin is off.
// deps must already have its defaults applied.
func Register(app core.App, deps service.Deps, cfg Config) *Plugin {
	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		return nil
	}
	if cfg.APIURL == "" {
		cfg.APIURL = apiURL
	}
	if cfg.Translator == nil {
		cfg.Translator = mail.NewTranslator("", "")
	}
	httpClient := cfg.Client
	if httpClient == nil {
		httpClient = fetch.NewClient(fetch.Options{Timeout: 10 * time.Second})
	}
	p := &Plugin{cfg: cfg, deps: deps, api: integrations.APIClient{HTTP: httpClient, Service: "Linear"}}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		p.bindRoutes(se)
		return se.Next()
	})
	return p
}

// Integrations gives the integration processors the plugin's uninstall
// hook. It is nil when the plugin is off.
func (p *Plugin) Integrations() *integrations.Plugin {
	if p == nil {
		return nil
	}
	return &integrations.Plugin{Service: Service, Uninstall: p.uninstall}
}

// UnfurlProvider unfurls Linear issues and projects. It is nil when the
// plugin is off.
func (p *Plugin) UnfurlProvider() *links.UnfurlProvider {
	if p == nil {
		return nil
	}
	return &links.UnfurlProvider{Name: "Linear", Unfurl: p.unfurl, CacheExpiry: time.Minute}
}

// settings is settings.linear of an integration.
type settings struct {
	Workspace workspace `json:"workspace"`
}

type workspace struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Key     string `json:"key"`
	LogoURL string `json:"logoUrl,omitempty"`
}

func settingsOf(integration *core.Record) settings {
	var s struct {
		Linear settings `json:"linear"`
	}
	_ = integration.UnmarshalJSONField("settings", &s)
	return s.Linear
}

// resource is a Linear URL that unfurls: https://linear.app/{workspace}/
// {issue|project}/{id}/{name}.
type resource struct {
	WorkspaceKey, Type, ID string
}

// parseURL is Linear.parseUrl, or nil when the URL is not an issue or a
// project of linear.app. The host matches in any case, as WHATWG URL
// parsing lowercases it in the Node server.
func parseURL(raw string) *resource {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Hostname(), "linear.app") {
		return nil
	}
	parts := strings.Split(u.Path, "/")
	if len(parts) < 4 || !slices.Contains([]string{present.UnfurlTypeIssue, present.UnfurlTypeProject}, parts[2]) || parts[3] == "" {
		return nil
	}
	return &resource{WorkspaceKey: parts[1], Type: parts[2], ID: parts[3]}
}

// unfurl is Linear.unfurl: an issue or project read with the team's
// integration for its workspace, or else its first one.
func (p *Plugin) unfurl(ctx context.Context, app core.App, raw string, actor *policy.Actor) (links.Unfurl, error) {
	r := parseURL(raw)
	if r == nil || actor == nil {
		return nil, nil
	}
	list, err := integrations.Find(app, Service, actor.TeamID(), integrations.Authenticated)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	integration := list[0]
	if i := slices.IndexFunc(list, func(rec *core.Record) bool { return settingsOf(rec).Workspace.Key == r.WorkspaceKey }); i >= 0 {
		integration = list[i]
	}

	unfurl, err := p.read(ctx, app, integration, r, actor)
	if err != nil {
		app.Logger().Warn("Failed to fetch resource from Linear", "error", err)
		return nil, &links.UnfurlError{Message: err.Error()}
	}
	return unfurl, nil
}

// read reads the resource with the integration's token, refreshed when it
// is about to expire.
func (p *Plugin) read(ctx context.Context, app core.App, integration *core.Record, r *resource, actor *policy.Actor) (links.Unfurl, error) {
	authn, err := integrations.IntegrationAuthentication(app, p.deps.SecretKey, integration)
	if err != nil || authn == nil {
		return nil, err
	}
	token := integrations.RefreshTokenIfNeeded(ctx, app, p.deps.SecretKey, authn, p.refreshToken)
	if r.Type == present.UnfurlTypeIssue {
		return p.unfurlIssue(ctx, token, r.ID, actor)
	}
	return p.unfurlProject(ctx, token, r.ID)
}

// uninstall revokes the integration's token at Linear. A failure is only
// logged, as the revocation is best effort.
func (p *Plugin) uninstall(ctx context.Context, app core.App, integration *core.Record) error {
	authn, err := integrations.IntegrationAuthentication(app, p.deps.SecretKey, integration)
	if err != nil || authn == nil {
		return err
	}
	if err := p.revokeAccess(ctx, authn.Token); err != nil {
		app.Logger().Error("Failed to revoke Linear access token", "error", err)
	}
	return nil
}
