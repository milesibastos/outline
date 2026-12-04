package web

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// renderOptions returns the options to render the shell with for the
// request's workspace team, which may be nil (getWorkspaceRenderOptions in
// server/routes/workspace.ts): its analytics integrations, and with public
// branding its name, description and avatar.
func (s *server) renderOptions(e *core.RequestEvent, team *core.Record) (renderOptions, error) {
	opts := renderOptions{}
	if team == nil {
		return opts, nil
	}
	var err error
	if opts.analytics, err = analyticsIntegrations(e.App, team.Id); err != nil {
		return opts, err
	}
	if !s.cfg.Auth.CloudHosted {
		opts.scriptSrc = analyticsScriptSrc(opts.analytics)
	}

	var prefs struct {
		PublicBranding bool `json:"publicBranding"`
	}
	_ = team.UnmarshalJSONField("preferences", &prefs)
	opts.branding = prefs.PublicBranding
	if prefs.PublicBranding {
		opts.title = team.GetString("name")
		opts.description = team.GetString("description")
		opts.shortcutIcon = s.publicAvatarURL(e.App, team)
	}
	return opts, nil
}

// analyticsIntegrations is Integration.findAnalyticsIntegrationsForTeam.
func analyticsIntegrations(app core.App, teamID string) ([]analytics, error) {
	var rows []struct {
		Service string `db:"service"`

		// Settings is NULL for an integration saved without settings.
		Settings sql.NullString `db:"settings"`
	}
	err := app.DB().Select("service", "settings").From("integrations").
		Where(dbx.HashExp{"teamId": teamID, "type": "analytics", "deletedAt": ""}).
		OrderBy("createdAt").All(&rows)
	if err != nil {
		return nil, err
	}
	out := make([]analytics, len(rows))
	for i, r := range rows {
		settings := json.RawMessage(r.Settings.String)
		if !json.Valid(settings) {
			settings = json.RawMessage("null")
		}
		out[i] = analytics{Service: r.Service, Settings: settings}
	}
	return out, nil
}

// analyticsScriptSrc is IntegrationHelper.getAnalyticsScriptSrc for a
// self-hosted installation: Google Analytics' hosts, or the host of a
// self-hosted analytics instance. Cloud hosting allows its services in the
// base policy instead.
func analyticsScriptSrc(integrations []analytics) []string {
	var out []string
	for _, a := range integrations {
		if a.Service == "google-analytics" {
			out = append(out, "www.googletagmanager.com", "www.google-analytics.com")
			continue
		}
		var settings struct {
			InstanceURL string `json:"instanceUrl"`
		}
		_ = json.Unmarshal(a.Settings, &settings)
		if u, err := url.Parse(settings.InstanceURL); err == nil && u.Host != "" {
			out = append(out, u.Host)
		}
	}
	return out
}

// avatarRedirect matches an attachments.redirect URL (attachmentRedirectRegex
// in shared/utils/ProsemirrorHelper.ts).
var avatarRedirect = regexp.MustCompile(`(?i)/api/attachments\.redirect\?id=([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`)

// publicAvatarURL is Team.publicAvatarUrl: an avatar uploaded as an
// attachment is linked to its file directly, signed when it is private, so
// that visitors without a session can load it.
func (s *server) publicAvatarURL(app core.App, team *core.Record) string {
	avatar := team.GetString("avatarUrl")
	m := avatarRedirect.FindStringSubmatch(avatar)
	if m == nil {
		return avatar
	}
	attachment, err := app.FindFirstRecordByFilter("attachments", "id = {:id} && teamId = {:team}",
		dbx.Params{"id": strings.ToLower(m[1]), "team": team.Id})
	if err != nil {
		return avatar
	}
	key := attachment.GetString("key")
	if attachment.GetString("acl") == "public-read" {
		return files.URLForKey(key)
	}
	signed, err := s.cfg.Files.SignedURL(key, time.Hour)
	if err != nil {
		return avatar
	}
	return signed
}

// workspaceRedirect is getWorkspaceRedirectUrl in
// server/routes/workspace.ts, which only applies when cloud hosted: a
// request for a workspace on another host goes to the workspace's URL, and
// in production a host without a usable workspace (none, or a suspended
// one) goes to the URL setting.
func (s *server) workspaceRedirect(e *core.RequestEvent, team *core.Record) string {
	if !s.cfg.Auth.CloudHosted {
		return ""
	}
	host := auth.RequestHost(e)
	if team != nil && team.GetString("suspendedAt") == "" {
		u, err := url.Parse(s.cfg.Auth.URL)
		teamHost := s.teamHost(team)
		if err != nil || teamHost == "" || teamHost == host {
			return ""
		}
		if port := u.Port(); port != "" {
			teamHost += ":" + port
		}
		u.Host = teamHost
		u.Path = e.Request.URL.Path
		u.RawPath = e.Request.URL.RawPath
		u.RawQuery = e.Request.URL.RawQuery
		return u.String()
	}
	if s.cfg.isProduction() && s.canonicalHost != "" && host != s.canonicalHost {
		return s.cfg.Auth.URL
	}
	return ""
}

// teamHost is the host of Team.url: the custom domain, else the subdomain
// of the base domain. It is "" for a workspace with neither.
func (s *server) teamHost(team *core.Record) string {
	if domain := team.GetString("domain"); domain != "" {
		return strings.ToLower(domain)
	}
	if sub := team.GetString("subdomain"); sub != "" {
		return sub + "." + auth.BaseDomain(s.cfg.Auth)
	}
	return ""
}
