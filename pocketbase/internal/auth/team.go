package auth

import (
	"database/sql"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// NewTeam returns a new, unsaved workspace with the Team model's defaults,
// which differ from the columns' for some fields, and what its
// setPreferences hook gives new workspaces: members may invite. Records
// copied from elsewhere (import-postgres) keep their own values, which is
// why this is not a create hook.
func NewTeam(app core.App, name, subdomain string) (*core.Record, error) {
	team, err := records.NewIn(app, "teams")
	if err != nil {
		return nil, err
	}
	team.Load(map[string]any{
		"name":            name,
		"subdomain":       subdomain,
		"guestSignin":     true,
		"passkeysEnabled": true,
		"preferences":     map[string]any{"membersCanInvite": true},
		"lastActiveAt":    types.NowDateTime(),
	})
	return team, nil
}

// TeamURL is Team.url: the workspace's custom domain on the URL setting's
// scheme and port, its subdomain when cloud hosted, or the URL setting.
func TeamURL(cfg Config, team *core.Record) string {
	if u := teamURL(cfg, team); u != "" {
		return u
	}
	return cfg.URL
}

// teamForHost is getTeamFromContext in server/utils/passport.ts. In a
// self-hosted deployment it is the newest workspace; when cloud hosted it is
// the workspace whose custom domain or subdomain the request came from.
// It returns nil when there is none.
func teamForHost(app core.App, cfg Config, host string) (*core.Record, error) {
	team := &core.Record{}
	q := app.RecordQuery("teams").AndWhere(dbx.HashExp{"deletedAt": ""}).Limit(1)

	if !cfg.CloudHosted {
		// createdAt has millisecond precision, so of workspaces created in
		// the same millisecond the last inserted is the newest.
		q = q.OrderBy("createdAt DESC", "rowid DESC")
	} else {
		base := urls.BaseDomain(cfg.URL)
		switch {
		case host == "" || host == base:
			return nil, nil
		case base != "" && strings.HasSuffix(host, "."+base):
			subdomain := strings.TrimSuffix(host, "."+base)
			q = q.AndWhere(dbx.HashExp{"subdomain": subdomain})
		default:
			q = q.AndWhere(dbx.HashExp{"domain": host})
		}
	}

	err := q.One(team)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return team, nil
}

// cookieDomain is getCookieDomain in shared/utils/domains.ts. When cloud
// hosted, cookies set on the base domain or on a workspace subdomain are
// shared by all of them, since sign-in finishes on the URL setting's host
// rather than the workspace's. It returns "" for a host-only cookie.
func cookieDomain(cfg Config, host string) string {
	if !cfg.CloudHosted {
		return ""
	}
	base := urls.BaseDomain(cfg.URL)
	if base == "" || isCustomDomain(base, host) {
		return ""
	}
	return base
}

// isCustomDomain is parseDomain(host).custom: whether host is neither the
// base domain nor one of its subdomains.
func isCustomDomain(base, host string) bool {
	return host != base && !strings.HasSuffix(host, "."+base)
}

// teamURL is Team.url for a workspace on its custom domain, or on a
// subdomain when cloud hosted, eg "https://acme.example.com". It returns ""
// otherwise, where the workspace is served from the URL setting's host.
func teamURL(cfg Config, team *core.Record) string {
	if domain := team.GetString("domain"); domain != "" {
		return hostURL(cfg, domain)
	}
	return subdomainURL(cfg, team)
}

// subdomainURL is the workspace's URL on its subdomain when cloud hosted,
// where the session cookie set on the base domain reaches it. It returns ""
// otherwise.
func subdomainURL(cfg Config, team *core.Record) string {
	subdomain, base := team.GetString("subdomain"), urls.BaseDomain(cfg.URL)
	if !cfg.CloudHosted || subdomain == "" || base == "" {
		return ""
	}
	return hostURL(cfg, subdomain+"."+base)
}

// hostURL is the URL setting's scheme and port on another host. The
// scheme's default port is left out, as JavaScript's URL.port is empty for
// it. The host is kept as it is, not percent-encoded, as Team.url writes a
// custom domain. It returns "" when the URL setting is not set.
func hostURL(cfg Config, host string) string {
	u, err := url.Parse(cfg.URL)
	if err != nil || cfg.URL == "" {
		return ""
	}
	port := u.Port()
	if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	return u.Scheme + "://" + host
}

// teamBaseURL is Team.url: the workspace's own URL, otherwise the URL
// setting.
func (h *handlers) teamBaseURL(e *core.RequestEvent, team *core.Record) string {
	if u := teamURL(h.cfg, team); u != "" {
		return u
	}
	return h.baseURL(e)
}

// tldSuffix matches a trailing top-level domain, as in Team.findAvailableSubdomain.
var tldSuffix = regexp.MustCompile(`(?i)\s*\.[a-z]{2,}\s*$`)

// normalizeSubdomain makes a requested subdomain valid the way
// Team.findAvailableSubdomain does: without a trailing top-level domain, then
// slugified to lowercase letters, digits and single dashes. One shorter than
// three characters, or a reserved one, becomes "team".
func normalizeSubdomain(requested string) string {
	isSeparator := func(r rune) bool { return r == '-' || unicode.IsSpace(r) }
	keep := func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}

	var words []string
	for _, word := range strings.FieldsFunc(strings.ToLower(tldSuffix.ReplaceAllString(requested, "")), isSeparator) {
		if word = strings.Map(keep, word); word != "" {
			words = append(words, word)
		}
	}
	slug := strings.Join(words, "-")
	if len(slug) < 3 || slices.Contains(urls.ReservedSubdomains, slug) {
		return "team"
	}
	return slug
}
