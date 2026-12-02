// Package links ports Outline's urls.* endpoints (server/routes/api/urls):
// whether a URL can be embedded in an iframe, and whether a custom domain
// points at this server. (internal/urls builds the app's own paths.)
package links

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/kv"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// httpClient fetches the pages checkEmbed reads the headers of.
var httpClient = fetch.Client(3*time.Second, fetch.AllowedFromEnv())

// lookupCNAME resolves a custom domain's CNAME record. Tests replace it.
var lookupCNAME = net.DefaultResolver.LookupCNAME

// Register binds the urls.* endpoints.
func Register(app core.App, deps service.Deps) {
	hundredPerHour := &service.Limit{Requests: 100, Window: time.Hour}
	routes := []service.Route{
		{Name: "urls.checkEmbed", Fn: checkEmbed, Limit: hundredPerHour},
		{Name: "urls.validateCustomDomain", Fn: validateCustomDomain(deps.Auth), Limit: hundredPerHour},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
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
	s, ok, err := api.Get[string](b, "url")
	if err != nil {
		return "", err
	}
	if !ok {
		return "", api.ValidationError("url: Required")
	}
	if !isURL(s) {
		return "", api.ValidationError("url: Must be a valid url")
	}
	return s, nil
}

// embedCacheTTL is how long a URL's embed check is kept (a day).
const embedCacheTTL = 24 * time.Hour

func checkEmbed(r *service.Request, b api.Body) error {
	u, err := readURL(b)
	if err != nil {
		return err
	}
	// The Node server caches the result in Redis; here it is a key in _kv.
	store := kv.New(r.E.App)
	key := "embed:" + u
	var result embedCheck
	if cached, ok, _ := store.Get(key); !ok || json.Unmarshal([]byte(cached), &result) != nil {
		result = checkEmbeddability(r.Ctx, u)
		if raw, err := json.Marshal(result); err == nil {
			_ = store.Set(key, string(raw), embedCacheTTL)
		}
	}
	body := map[string]any{"embeddable": result.Embeddable}
	if result.Reason != "" {
		body["reason"] = result.Reason
	}
	return api.OK(r.E, body)
}

// hostEnd ends a hostname in Team.findByDomain.
var hostEnd = regexp.MustCompile(`[/:?]`)

func validateCustomDomain(cfg auth.Config) service.Handler {
	return func(r *service.Request, b api.Body) error {
		hostname, ok, err := api.Get[string](b, "hostname")
		if err != nil {
			return err
		}
		if !ok {
			return api.ValidationError("hostname: Required")
		}

		// Team.findByDomain, and a share on that domain.
		domain := strings.TrimPrefix(strings.TrimPrefix(hostname, "https:"), "http:")
		domain = strings.ToLower(hostEnd.Split(strings.TrimPrefix(domain, "//"), 2)[0])
		inUse, err := exists(r.E.App, "teams", dbx.HashExp{"domain": domain, "deletedAt": ""})
		if err == nil && !inUse {
			inUse, err = exists(r.E.App, "shares", dbx.HashExp{"domain": hostname})
		}
		if err != nil {
			return err
		}
		if inUse {
			return api.ValidationError("Domain is already in use")
		}

		ctx, cancel := context.WithTimeout(r.Ctx, 10*time.Second)
		defer cancel()
		cname, err := lookupCNAME(ctx, hostname)
		var dnsErr *net.DNSError
		switch {
		case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
			return &api.Error{Status: http.StatusNotFound, ID: "not_found", Message: "No CNAME record found"}
		case err != nil:
			return api.ValidationError("Invalid domain")
		// Go answers the host itself when it has no CNAME, where Node's
		// resolveCname fails.
		case cname == "" || strings.EqualFold(strings.TrimSuffix(cname, "."), strings.TrimSuffix(hostname, ".")):
			return api.ValidationError("No CNAME record found")
		// The record must point at the base domain, or a subdomain of it.
		case auth.IsCustomDomain(cfg, cname):
			return api.ValidationError("CNAME is not configured correctly")
		}
		return api.OK(r.E, map[string]any{"success": true})
	}
}

func exists(app core.App, collection string, where dbx.Expression) (bool, error) {
	var n int
	err := app.RecordQuery(collection).Select("count(*)").AndWhere(where).Limit(1).Row(&n)
	return n > 0, err
}
