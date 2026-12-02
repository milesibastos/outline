// Package gitea ports the Gitea plugin (plugins/gitea/server): a team admin
// connects a Gitea instance with its own OAuth app (gitea.connect,
// gitea.callback), the repositories they reach become issue sources, and
// links to issues, pull requests and repositories unfurl.
package gitea

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Service is the integrations' service (IntegrationService.Gitea).
const Service = "gitea"

// Config configures the plugin, which has no environment variables.
type Config struct {
	// Client calls Gitea. By default it is the Node server's fetch, which
	// refuses private addresses, with a ten second timeout.
	Client *http.Client
}

// Plugin is the Gitea plugin: its routes and hooks.
type Plugin struct {
	deps service.Deps
	api  integrations.APIClient
}

// Register binds the routes. deps must already have its defaults applied.
func Register(app core.App, deps service.Deps, cfg Config) *Plugin {
	httpClient := cfg.Client
	if httpClient == nil {
		httpClient = fetch.NewClient(fetch.Options{Timeout: 10 * time.Second})
	}
	p := &Plugin{deps: deps, api: integrations.APIClient{HTTP: httpClient, Service: "Gitea"}}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		p.bindRoutes(se)
		return se.Next()
	})
	return p
}

// Integrations gives the integration processors the plugin's issue
// sources (GiteaIssueProvider). Gitea has no application webhooks.
func (p *Plugin) Integrations() *integrations.Plugin {
	return &integrations.Plugin{Service: Service, FetchSources: p.fetchSources}
}

// UnfurlProvider unfurls Gitea issues, pull requests and repositories.
func (p *Plugin) UnfurlProvider() *links.UnfurlProvider {
	return &links.UnfurlProvider{Name: "Gitea", Unfurl: p.unfurl, CacheExpiry: time.Minute}
}

// settings is settings.gitea of an integration.
type settings struct {
	URL          string        `json:"url"`
	Installation *installation `json:"installation,omitempty"`
}

// installation is the Gitea account an integration connects, once its
// OAuth flow completed.
type installation struct {
	ID      int64   `json:"id"`
	Account account `json:"account"`
}

type account struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatarUrl"`
}

func settingsOf(integration *core.Record) settings {
	var s struct {
		Gitea settings `json:"gitea"`
	}
	_ = integration.UnmarshalJSONField("settings", &s)
	return s.Gitea
}

// findOne is the first of the team's Gitea integrations that match where,
// or nil.
func findOne(app core.App, teamID string, where dbx.Expression) (*core.Record, error) {
	rec := &core.Record{}
	err := app.RecordQuery(integrations.Collection).
		AndWhere(dbx.HashExp{"service": Service, "teamId": teamID, "deletedAt": ""}).
		AndWhere(where).
		Limit(1).One(rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

// token is the integration's access token, refreshed with the stored OAuth
// app when it is about to expire, or empty when it has no authentication.
func (p *Plugin) token(ctx context.Context, app core.App, integration *core.Record, instance string) (string, error) {
	rec, err := app.FindRecordById(integrations.AuthenticationsCollection, integration.GetString("authenticationId"))
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	authn, err := integrations.LoadAuthentication(rec, p.deps.SecretKey)
	if err != nil {
		return "", err
	}
	return integrations.RefreshTokenIfNeeded(ctx, app, p.deps.SecretKey, authn, func(ctx context.Context, refreshToken string) (*integrations.TokenResponse, error) {
		if authn.ClientID == "" || authn.ClientSecret == "" {
			return nil, errors.New("Gitea integration is missing client credentials")
		}
		return p.api.RequestToken(ctx, instance+"/login/oauth/access_token", map[string]string{
			"refresh_token": refreshToken,
			"client_id":     authn.ClientID,
			"client_secret": authn.ClientSecret,
			"grant_type":    "refresh_token",
		})
	}), nil
}

// get calls the instance's API (Gitea.request).
func (p *Plugin) get(ctx context.Context, instance, token, path string, out any) (http.Header, error) {
	return p.api.Get(ctx, instance+"/api/v1", path, token, out)
}

// fetchSources is GiteaIssueProvider.fetchSources: the repositories the
// user who connected the integration reaches, 50 at most. A failure is
// logged and leaves no sources, as in Node.
func (p *Plugin) fetchSources(ctx context.Context, app core.App, integration *core.Record) ([]integrations.IssueSource, error) {
	instance := settingsOf(integration).URL
	token, err := p.token(ctx, app, integration, instance)
	if err != nil || token == "" || instance == "" {
		app.Logger().Warn("Gitea integration without authentication", "error", err)
		return []integrations.IssueSource{}, nil
	}
	var repos []repository
	if _, err := p.get(ctx, instance, token, "/user/repos?limit=50", &repos); err != nil {
		app.Logger().Warn("Failed to fetch repositories from Gitea", "error", err)
		return []integrations.IssueSource{}, nil
	}
	sources := make([]integrations.IssueSource, len(repos))
	for i, r := range repos {
		sources[i] = integrations.IssueSource{
			ID:      strconv.FormatInt(r.ID, 10),
			Name:    r.Name,
			Owner:   integrations.Owner{ID: strconv.FormatInt(r.Owner.ID, 10), Name: r.Owner.Login},
			Service: Service,
		}
	}
	return sources, nil
}

// user is a Gitea user (UserSchema).
type user struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	FullName  string `json:"full_name"`
	AvatarURL string `json:"avatar_url"`
}

// issue is an issue or a pull request.
type issue struct {
	Number    int64  `json:"number"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	HTMLURL   string `json:"html_url"`
	State     string `json:"state"`
	User      user   `json:"user"`
	CreatedAt string `json:"created_at"`
	Labels    []struct {
		Name  string `json:"name"`
		Color string `json:"color"`
	} `json:"labels"`

	// Merged and Draft are a pull request's.
	Merged bool `json:"merged"`
	Draft  bool `json:"draft"`
}

type repository struct {
	ID              int64    `json:"id"`
	Name            string   `json:"name"`
	Description     string   `json:"description"`
	HTMLURL         string   `json:"html_url"`
	AvatarURL       string   `json:"avatar_url"`
	Private         bool     `json:"private"`
	Internal        bool     `json:"internal"`
	Owner           user     `json:"owner"`
	Topics          []string `json:"topics"`
	OpenIssuesCount int64    `json:"open_issues_count"`
	CreatedAt       string   `json:"created_at"`
}

// unfurl is Gitea.unfurl: a resource of the instance of the first of the
// team's connected integrations whose URL it is on.
func (p *Plugin) unfurl(ctx context.Context, app core.App, raw string, actor *policy.Actor) (links.Unfurl, error) {
	if actor == nil {
		return nil, nil
	}
	var list []*core.Record
	err := app.RecordQuery(integrations.Collection).
		AndWhere(dbx.HashExp{"service": Service, "teamId": actor.TeamID(), "deletedAt": ""}).
		AndWhere(dbx.NewExp("[[authenticationId]] IN (SELECT [[id]] FROM {{" + integrations.AuthenticationsCollection + "}})")).
		All(&list)
	if err != nil {
		return nil, err
	}
	var (
		r           *resource
		integration *core.Record
		instance    string
	)
	for _, rec := range list {
		// Integrations without an installation have not completed OAuth.
		if s := settingsOf(rec); s.Installation != nil {
			if r = parseURL(raw, s.URL); r != nil {
				integration, instance = rec, s.URL
				break
			}
		}
	}
	if r == nil || instance == "" {
		return nil, nil
	}
	token, err := p.token(ctx, app, integration, instance)
	if err != nil {
		return nil, err
	}
	unfurl, err := p.read(ctx, instance, token, r)
	if err != nil {
		app.Logger().Warn("Failed to fetch resource from Gitea", "error", err)
		return nil, &links.UnfurlError{Message: err.Error()}
	}
	return unfurl, nil
}

// read reads the resource and presents it as an unfurl.
func (p *Plugin) read(ctx context.Context, instance, token string, r *resource) (links.Unfurl, error) {
	repoPath := "/repos/" + url.PathEscape(r.Owner) + "/" + url.PathEscape(r.Repo)
	switch r.Type {
	case present.UnfurlTypeIssue, present.UnfurlTypePR:
		kind := "/issues/"
		if r.Type == present.UnfurlTypePR {
			kind = "/pulls/"
		}
		var i issue
		if _, err := p.get(ctx, instance, token, repoPath+kind+strconv.FormatInt(r.ID, 10), &i); err != nil {
			return nil, err
		}
		if r.Type == present.UnfurlTypePR {
			return pullRequestUnfurl(&i), nil
		}
		return issueUnfurl(&i), nil
	}

	// The repository and its count of closed issues, which is zero when its
	// issue tracker is disabled.
	var (
		repo   repository
		closed int64
		wg     sync.WaitGroup
	)
	wg.Go(func() {
		var list []struct{}
		if h, err := p.get(ctx, instance, token, repoPath+"/issues?state=closed&type=issues&limit=1", &list); err == nil {
			closed, _ = strconv.ParseInt(h.Get("X-Total-Count"), 10, 64)
		}
	})
	_, err := p.get(ctx, instance, token, repoPath, &repo)
	wg.Wait()
	if err != nil {
		return nil, err
	}
	return repositoryUnfurl(&repo, closed), nil
}

// issueUnfurl is Gitea.transformIssue.
func issueUnfurl(i *issue) links.Unfurl {
	labels := make([]map[string]any, len(i.Labels))
	for n, l := range i.Labels {
		labels[n] = map[string]any{"name": l.Name, "color": normalizeColor(l.Color)}
	}
	return links.Unfurl{
		"type":        present.UnfurlTypeIssue,
		"url":         i.HTMLURL,
		"id":          "#" + strconv.FormatInt(i.Number, 10),
		"title":       i.Title,
		"description": present.Nullable(i.Body),
		"author":      map[string]any{"name": i.User.Login, "avatarUrl": i.User.AvatarURL},
		"labels":      labels,
		"state":       map[string]any{"name": i.State, "color": colorForStatus(i.State, false)},
		"createdAt":   i.CreatedAt,
	}
}

// pullRequestUnfurl is Gitea.transformPullRequest.
func pullRequestUnfurl(pr *issue) links.Unfurl {
	state := pr.State
	if pr.Merged {
		state = "merged"
	}
	return links.Unfurl{
		"type":        present.UnfurlTypePR,
		"url":         pr.HTMLURL,
		"id":          "#" + strconv.FormatInt(pr.Number, 10),
		"title":       pr.Title,
		"description": pr.Body,
		"author":      map[string]any{"name": pr.User.Login, "avatarUrl": pr.User.AvatarURL},
		"state":       map[string]any{"name": state, "color": colorForStatus(state, pr.Draft), "draft": pr.Draft},
		"createdAt":   pr.CreatedAt,
	}
}

// repositoryUnfurl is Gitea.transformRepository: its progress is the share
// of its issues that are closed.
func repositoryUnfurl(r *repository, closed int64) links.Unfurl {
	visibility := "public"
	switch {
	case r.Private:
		visibility = "private"
	case r.Internal:
		visibility = "internal"
	}
	progress := 0.0
	if total := r.OpenIssuesCount + closed; total > 0 {
		progress = float64(closed) / float64(total)
	}
	labels := make([]map[string]any, len(r.Topics))
	for i, topic := range r.Topics {
		labels[i] = map[string]any{"name": topic, "color": defaultLabelColor}
	}
	lead := r.Owner.FullName
	if lead == "" {
		lead = r.Owner.Login
	}
	u := links.Unfurl{
		"type":        present.UnfurlTypeProject,
		"url":         r.HTMLURL,
		"id":          strconv.FormatInt(r.ID, 10),
		"name":        r.Name,
		"color":       colorForRepository(r.ID),
		"description": present.Nullable(r.Description),
		"lead":        map[string]any{"name": lead, "avatarUrl": r.Owner.AvatarURL},
		"state":       map[string]any{"type": visibility, "name": strings.ToUpper(visibility[:1]) + visibility[1:], "color": colorForVisibility(visibility)},
		"labels":      labels,
		"progress":    progress,
		"createdAt":   r.CreatedAt,
		"targetDate":  nil,
	}
	if r.AvatarURL != "" {
		u["avatarUrl"] = r.AvatarURL
	}
	return u
}
