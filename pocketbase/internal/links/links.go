// Package links ports Outline's urls.* endpoints (server/routes/api/urls):
// whether a URL can be embedded in an iframe, and whether a custom domain
// points at this server. (internal/urls builds the app's own paths.)
package links

import (
	"context"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Register binds the urls.* endpoints. files signs the preview images of
// public share unfurls, and providers unfurl external URLs, fallbacks
// last. Nil providers, of plugins that are off, are left out.
func Register(app core.App, deps service.Deps, files files.Config, providers ...*UnfurlProvider) {
	u := &unfurler{cfg: deps.Auth, files: files, content: deps.Content, providers: sortProviders(providers)}
	clearUnfurlsOnChange(app)
	hundredPerHour := &service.Limit{Requests: 100, Window: time.Hour}
	routes := []service.Route{
		{Name: "urls.checkEmbed", Fn: checkEmbed, Limit: hundredPerHour},
		{Name: "urls.validateCustomDomain", Fn: validateCustomDomain(deps.Auth), Limit: hundredPerHour},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)

		// urls.unfurl also serves anonymous requests, for public shares.
		se.Router.POST("/api/urls.unfurl", u.serve).Bind(
			api.Envelope(),
			auth.OptionalUser(deps.Auth),
			api.RequireCSRFToken(deps.SecretKey, auth.SessionCookie),
			api.RateLimit(1000, time.Hour, userOrIP),
		)
		return se.Next()
	})
}

// httpClient fetches the pages checkEmbed reads the headers of.
var httpClient = fetch.NewClient(fetch.Options{Timeout: 3 * time.Second})

// lookupCNAME resolves a custom domain's CNAME record. Tests replace it.
var lookupCNAME = net.DefaultResolver.LookupCNAME

// userOrIP keys urls.unfurl's rate limit: the user, or the address of an
// anonymous request.
func userOrIP(e *core.RequestEvent) string {
	if user, _ := auth.CurrentUser(e); user != nil {
		return "user:" + user.Id
	}
	return "ip:" + e.RealIP()
}

// isURL is isUrl in shared/utils/urls.ts with its default options: an
// absolute URL with a host, of any protocol but the script and file ones.
func isURL(s string) bool {
	if strings.Contains(s, "\n") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "javascript", "file", "vbscript", "data":
		return false
	}
	return u.Host != "" || strings.HasPrefix(u.Opaque, "//") || strings.HasPrefix(u.Opaque, "http")
}

func readURL(b api.Body) (string, error) {
	s, err := b.Required("url")
	if err != nil {
		return "", err
	}

	// z.url() trims the url before checking it, and passes on the trimmed one.
	s = strings.TrimSpace(s)
	if !isURL(s) {
		return "", api.ValidationError("url: Must be a valid url")
	}
	return s, nil
}

func checkEmbed(r *service.Request, b api.Body) error {
	u, err := readURL(b)
	if err != nil {
		return err
	}
	result := checkEmbeddability(r.Ctx, u)
	body := map[string]any{"embeddable": result.Embeddable}
	if result.Reason != "" {
		body["reason"] = result.Reason
	}
	return api.OK(r.E, body)
}

// scheme is the scheme and slashes that Team.findByDomain strips.
var scheme = regexp.MustCompile(`(https?:)?//`)

// teamDomain is Team.findByDomain's normalization: the host of a URL or
// hostname, lowercased.
func teamDomain(s string) string {
	if loc := scheme.FindStringIndex(s); loc != nil {
		s = s[:loc[0]] + s[loc[1]:]
	}
	if i := strings.IndexAny(s, "/:?"); i >= 0 {
		s = s[:i]
	}
	return strings.ToLower(s)
}

func validateCustomDomain(cfg auth.Config) service.Handler {
	return func(r *service.Request, b api.Body) error {
		hostname, err := b.Required("hostname")
		if err != nil {
			return err
		}

		// Team.findByDomain, and a share on that domain.
		inUse, err := domainInUse(r.E.App, "teams", teamDomain(hostname), dbx.HashExp{"deletedAt": ""})
		if err == nil && !inUse {
			inUse, err = domainInUse(r.E.App, "shares", hostname)
		}
		if err != nil {
			return err
		}
		if inUse {
			return api.ValidationError("Domain is already in use")
		}

		// Look up the rooted name. Otherwise the resolver tries its search
		// domains first and may answer for another name, which Node's
		// resolveCname does not do.
		name := hostname
		if name != "" && !strings.HasSuffix(name, ".") {
			name += "."
		}
		ctx, cancel := context.WithTimeout(r.Ctx, 10*time.Second)
		defer cancel()
		cname, err := lookupCNAME(ctx, name)
		var dnsErr *net.DNSError
		switch {
		case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
			return api.NotFoundError("No CNAME record found")
		case err != nil:
			return api.ValidationError("Invalid domain")

		// Go answers the host itself when it has no CNAME, where Node's
		// resolveCname fails.
		case cname == "" || strings.EqualFold(strings.TrimSuffix(cname, "."), strings.TrimSuffix(hostname, ".")):
			return api.ValidationError("No CNAME record found")

		// The record must point at the base domain, or a subdomain of it.
		case auth.IsCustomDomain(cfg, strings.TrimSuffix(strings.ToLower(cname), ".")):
			return api.ValidationError("CNAME is not configured correctly")
		}
		return api.OK(r.E, map[string]any{"success": true})
	}
}

// domainInUse reports whether a record of collection has domain. The term
// that excludes an empty domain lets SQLite use the partial unique index on
// domain.
func domainInUse(app core.App, collection, domain string, where ...dbx.Expression) (bool, error) {
	where = append(where, dbx.HashExp{"domain": domain}, dbx.NewExp("domain != ''"))
	n, err := app.CountRecords(collection, where...)
	return n > 0, err
}
