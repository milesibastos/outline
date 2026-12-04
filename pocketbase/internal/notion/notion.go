// Package notion ports the Notion plugin (plugins/notion/server): a team
// admin connects a Notion workspace (notion.callback, after the web app
// sends them to Notion's consent screen), as an import integration, and
// imports its pages with the client here. The importer itself is in the
// imports package, with the others.
//
// The plugin is on when NOTION_CLIENT_ID and NOTION_CLIENT_SECRET are set.
package notion

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/env"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Service is the integrations' service (IntegrationService.Notion).
const Service = "notion"

// What plugins/notion/shared/NotionUtils.ts shares with the web app.
const (
	// settingsPath is the import settings page.
	settingsPath = "/settings/import"

	// nonceCookie holds the nonce the web app put in the OAuth state
	// (NotionOAuthNonceCookie).
	nonceCookie = "notionOAuthNonce"

	// callbackPath is where Notion sends the user back.
	callbackPath = "/api/notion.callback"
)

const apiURL = "https://api.notion.com"

// Config configures the plugin (plugins/notion/server/env.ts).
type Config struct {
	// ClientID and ClientSecret are the Notion OAuth app
	// (NOTION_CLIENT_ID and NOTION_CLIENT_SECRET).
	ClientID, ClientSecret string

	// APIURL is api.notion.com, for tests.
	APIURL string

	// HTTP calls Notion. Its requests time out after a minute each, as the
	// Node client's.
	HTTP *http.Client

	// Logger logs the client's retries and skipped blocks.
	Logger *slog.Logger
}

// ConfigFromEnv reads the Node server's environment variables.
func ConfigFromEnv() Config {
	return Config{ClientID: env.Get("NOTION_CLIENT_ID"), ClientSecret: env.Get("NOTION_CLIENT_SECRET")}
}

// Enabled reports whether the plugin is on.
func (cfg Config) Enabled() bool { return cfg.ClientID != "" && cfg.ClientSecret != "" }

func (cfg Config) withDefaults() Config {
	if cfg.APIURL == "" {
		cfg.APIURL = apiURL
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return cfg
}

// Register binds notion.callback when the plugin is on.
// deps must already have its defaults applied.
func Register(app core.App, deps service.Deps, cfg Config) {
	if !cfg.Enabled() {
		return
	}
	cfg = cfg.withDefaults()
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		se.Router.GET(callbackPath, integrations.OAuthCallback(deps, integrations.Callback{
			Name: "Notion", NonceCookie: nonceCookie,
			Authorize: policy.CanCreateIntegration, FailureReason: "unknown", ErrorURL: errorURL,
			Install: func(r *service.Request, code string) (string, error) { return install(r, deps, cfg, code) },
		})).Bind(auth.PluginCallback(deps.Auth, callbackPath, errorURL("unauthenticated"), integrations.ValidateExclusiveCallback)...)
		return se.Next()
	})
}

// errorURL is NotionUtils.errorUrl.
func errorURL(reason string) string {
	return settingsPath + "?" + url.Values{"error": {reason}, "service": {Service}}.Encode()
}

// successURL is NotionUtils.successUrl.
func successURL(integrationID string) string {
	return settingsPath + "?" + url.Values{"integrationId": {integrationID}, "service": {Service}, "success": {""}}.Encode()
}

// install is the end of notion.callback: it stores the token and the
// workspace as an import integration.
func install(r *service.Request, deps service.Deps, cfg Config, code string) (string, error) {
	// The call to Notion happens outside the transaction, which would
	// otherwise hold SQLite's only writer while it waits.
	token, err := oauthAccess(r.Ctx, cfg, deps.Auth.URL+callbackPath, code)
	if err != nil {
		return "", err
	}
	user, teamID := r.Actor.User, r.Actor.TeamID()
	var integrationID string
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		authn, err := integrations.SaveAuthentication(tx, deps.SecretKey, map[string]any{
			"service": Service, "userId": user.Id, "teamId": teamID, "token": token.AccessToken,
		})
		if err != nil {
			return err
		}
		ws := map[string]any{"id": token.WorkspaceID, "name": "Notion import"}
		if token.WorkspaceName != nil {
			ws["name"] = *token.WorkspaceName
		}
		if icon := token.workspaceIcon(); icon != "" {
			ws["iconUrl"] = icon
		}
		rec, err := records.NewIn(tx, integrations.Collection)
		if err != nil {
			return err
		}
		rec.Load(map[string]any{
			"service": Service, "type": policy.IntegrationTypeImport, "userId": user.Id, "teamId": teamID,
			"authenticationId": authn.Id, "settings": map[string]any{"externalWorkspace": ws},
		})
		if err := tx.WithContext(r.Audited(reqctx.EventOptions{Name: "create"})).Save(rec); err != nil {
			return err
		}
		integrationID = rec.Id
		return nil
	})
	if err != nil {
		return "", err
	}
	return successURL(integrationID), nil
}

// accessToken is AccessTokenResponseSchema.
type accessToken struct {
	AccessToken   string  `json:"access_token"`
	BotID         string  `json:"bot_id"`
	WorkspaceID   string  `json:"workspace_id"`
	WorkspaceName *string `json:"workspace_name"`
	WorkspaceIcon *string `json:"workspace_icon"`
}

// workspaceIcon is the workspace's icon when it is a URL or an emoji, as
// the schema keeps it.
func (t *accessToken) workspaceIcon() string {
	if t.WorkspaceIcon == nil {
		return ""
	}
	if icon := *t.WorkspaceIcon; urls.IsURL(icon) || hasEmoji(icon) {
		return icon
	}
	return ""
}

// hasEmoji approximates emoji-regex's test: a character of the emoji
// blocks, which hold the pictographs, symbols and regional indicators, one
// of the emoji outside them, or a keycap.
func hasEmoji(s string) bool {
	for _, r := range s {
		switch {
		case r >= 0x1F000 && r <= 0x1FAFF, r >= 0x2600 && r <= 0x27BF, r >= 0x2300 && r <= 0x23FF, r >= 0x2B00 && r <= 0x2BFF:
			return true
		case r == 0x3030 || r == 0x303D || r == 0x3297 || r == 0x3299:
			return true
		case r == 0x00A9 || r == 0x00AE || r == 0x203C || r == 0x2049 || r == 0x20E3 || r == 0x2122 || r == 0x2139 || r == 0x24C2:
			return true
		case r >= 0x2194 && r <= 0x2199, r == 0x21A9 || r == 0x21AA, r == 0x2934 || r == 0x2935:
			return true
		case r == 0x25AA || r == 0x25AB || r == 0x25B6 || r == 0x25C0, r >= 0x25FB && r <= 0x25FE:
			return true
		}
	}
	return false
}

// oauthAccess is NotionClient.oauthAccess: it exchanges the code for the
// workspace's token.
func oauthAccess(ctx context.Context, cfg Config, redirectURI, code string) (*accessToken, error) {
	raw, _ := json.Marshal(map[string]string{"grant_type": "authorization_code", "code": code, "redirect_uri": redirectURI})
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.APIURL+"/v1/oauth/token", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(cfg.ClientID, cfg.ClientSecret)
	res, err := cfg.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	// The Node server reads the body whatever the status, and fails when
	// it is not a token.
	var token accessToken
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&token); err != nil {
		return nil, err
	}
	if token.AccessToken == "" || token.BotID == "" || token.WorkspaceID == "" {
		return nil, fmt.Errorf("Invalid Notion token response; status: %d", res.StatusCode)
	}
	return &token, nil
}
