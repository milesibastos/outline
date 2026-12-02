// Package figma ports the Figma plugin (plugins/figma/server): a user links
// their Figma account (figma.callback, after the web app sends them to
// Figma's consent screen), and links to Figma files they can open unfurl
// with the file's name, creator and thumbnail. Other links fall through to
// Iframely.
//
// The plugin is on when FIGMA_CLIENT_ID and FIGMA_CLIENT_SECRET are set.
package figma

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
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

// Service is the integrations' service (IntegrationService.Figma).
const Service = "figma"

// apiURL is Figma's API (FigmaUtils.tokenUrl, refreshUrl and accountUrl).
const apiURL = "https://api.figma.com"

// Config configures the plugin (plugins/figma/server/env.ts).
type Config struct {
	// ClientID and ClientSecret are the Figma OAuth app (FIGMA_CLIENT_ID
	// and FIGMA_CLIENT_SECRET).
	ClientID, ClientSecret string

	// CDNURL serves the app's images (CDN_URL), such as Figma's favicon.
	CDNURL string

	// APIURL is api.figma.com, for tests.
	APIURL string

	// Client calls Figma. By default it is the Node server's fetch, which
	// refuses private addresses, with a ten second timeout.
	Client *http.Client
}

// ConfigFromEnv reads the Node server's environment variables.
func ConfigFromEnv(cdnURL string) Config {
	return Config{ClientID: os.Getenv("FIGMA_CLIENT_ID"), ClientSecret: os.Getenv("FIGMA_CLIENT_SECRET"), CDNURL: cdnURL}
}

// Plugin is the Figma plugin: its route and unfurl provider.
type Plugin struct {
	cfg  Config
	deps service.Deps
	api  integrations.APIClient

	// basic authenticates the app at the token endpoints.
	basic http.Header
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
	httpClient := cfg.Client
	if httpClient == nil {
		httpClient = fetch.NewClient(fetch.Options{Timeout: 10 * time.Second})
	}
	p := &Plugin{
		cfg: cfg, deps: deps, api: integrations.APIClient{HTTP: httpClient, Service: "Figma"},
		basic: http.Header{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte(cfg.ClientID+":"+cfg.ClientSecret))}},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		p.bindRoutes(se)
		return se.Next()
	})
	return p
}

// UnfurlProvider unfurls Figma files. It is nil when the plugin is off.
func (p *Plugin) UnfurlProvider() *links.UnfurlProvider {
	if p == nil {
		return nil
	}
	return &links.UnfurlProvider{Name: "Figma", Unfurl: p.unfurl, CacheExpiry: 10 * time.Minute}
}

// settings is settings.figma of an integration.
type settings struct {
	Account account `json:"account"`
}

type account struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Email     string `json:"email"`
	AvatarURL string `json:"avatarUrl"`
}

// fileTypes are the kinds of Figma file that unfurl: design files, FigJam
// boards, slides, Buzz, sites and Make.
var fileTypes = []string{"design", "board", "slides", "buzz", "site", "make"}

// parseKey is Figma.parseUrl: the key of the Figma file at the URL, or
// empty.
func parseKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Hostname() != "www.figma.com" && u.Hostname() != "figma.com") {
		return ""
	}
	parts := strings.Split(u.Path, "/")
	if len(parts) < 3 || !slices.Contains(fileTypes, parts[1]) {
		return ""
	}
	return parts[2]
}

// unfurl is Figma.unfurl: the file's metadata, read with the first of the
// user's linked Figma accounts that can open it. Without one, or when Figma
// fails, the link falls through to the next provider.
func (p *Plugin) unfurl(ctx context.Context, app core.App, raw string, actor *policy.Actor) (links.Unfurl, error) {
	key := parseKey(raw)
	if key == "" || actor == nil {
		return nil, nil
	}
	list, err := integrations.Find(app, Service, actor.TeamID(), dbx.And(
		dbx.HashExp{"type": policy.IntegrationTypeLinkedAccount, "userId": actor.User.Id},
		integrations.Authenticated,
	))
	if err != nil {
		return nil, err
	}
	for _, integration := range list {
		file, err := p.fileMetadata(ctx, app, integration, key)
		if err != nil {
			app.Logger().Error("Error fetching Figma file metadata for integration "+integration.Id, "error", err)
			continue
		}
		if file == nil {
			continue
		}
		return links.Unfurl{
			"type":         present.UnfurlTypeURL,
			"url":          raw,
			"title":        file.Name,
			"description":  "Created by " + file.Creator.Handle,
			"thumbnailUrl": file.ThumbnailURL,
			"faviconUrl":   p.cfg.CDNURL + "/images/figma.png",
		}, nil
	}
	return nil, nil
}

// file is the metadata of a Figma file.
type file struct {
	Name         string `json:"name"`
	ThumbnailURL string `json:"thumbnail_url"`
	Creator      struct {
		Handle string `json:"handle"`
	} `json:"creator"`
}

// fileMetadata reads the file's metadata as the integration's account, or
// nil when the account cannot open it.
func (p *Plugin) fileMetadata(ctx context.Context, app core.App, integration *core.Record, key string) (*file, error) {
	authn, err := integrations.IntegrationAuthentication(app, p.deps.SecretKey, integration)
	if err != nil || authn == nil {
		return nil, err
	}
	token := integrations.RefreshTokenIfNeeded(ctx, app, p.deps.SecretKey, authn, p.refreshToken)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.cfg.APIURL+"/v1/files/"+url.PathEscape(key)+"/meta", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := p.api.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	// Another answer than 200 means the account cannot open the file.
	if res.StatusCode != http.StatusOK {
		return nil, nil
	}
	var meta struct {
		File file `json:"file"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&meta); err != nil {
		return nil, err
	}
	return &meta.File, nil
}

// oauthAccess is Figma.oauthAccess.
func (p *Plugin) oauthAccess(ctx context.Context, code string) (*integrations.TokenResponse, error) {
	return p.api.RequestToken(ctx, p.cfg.APIURL+"/v1/oauth/token", url.Values{
		"code":         {code},
		"redirect_uri": {p.deps.Auth.URL + callbackPath},
		"grant_type":   {"authorization_code"},
	}, p.basic)
}

// refreshToken is Figma.refreshToken. Figma keeps the refresh token.
func (p *Plugin) refreshToken(ctx context.Context, refreshToken string) (*integrations.TokenResponse, error) {
	return p.api.RequestToken(ctx, p.cfg.APIURL+"/v1/oauth/refresh", url.Values{"refresh_token": {refreshToken}}, p.basic)
}

// me is the Figma account a token is for.
type me struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
	Email  string `json:"email"`
	ImgURL string `json:"img_url"`
}

// installedAccount is Figma.getInstalledAccount.
func (p *Plugin) installedAccount(ctx context.Context, token string) (*me, error) {
	var m me
	_, err := p.api.Get(ctx, p.cfg.APIURL, "/v1/me", token, &m)
	return &m, err
}
