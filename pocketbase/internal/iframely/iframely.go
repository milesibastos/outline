// Package iframely ports the Iframely plugin (plugins/iframely/server): it
// unfurls any external URL through Iframely's API, after every other
// unfurl provider.
package iframely

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/env"
	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// DefaultURL is Iframely's cloud service.
const DefaultURL = "https://iframe.ly"

// maxResponse bounds the response read from Iframely.
const maxResponse = 1 << 20

// Config configures the plugin (plugins/iframely/server/env.ts).
type Config struct {
	// URL is Iframely's address (IFRAMELY_URL), DefaultURL by default.
	URL string

	// APIKey is the API key (IFRAMELY_API_KEY), which the cloud service
	// needs.
	APIKey string

	// CDNURL serves the app's images (CDN_URL).
	CDNURL string

	// Client calls Iframely. By default it is a fetch client that refuses
	// private addresses, with a 10 second timeout.
	Client *http.Client
}

// ConfigFromEnv reads the Node server's environment variables. cdnURL is
// the web app's CDN_URL.
func ConfigFromEnv(cdnURL string) Config {
	return Config{URL: env.Get("IFRAMELY_URL"), APIKey: env.Get("IFRAMELY_API_KEY"), CDNURL: cdnURL}
}

// Enabled reports whether the plugin is configured: the cloud service
// with an API key, or a self-hosted Iframely, which needs none. A
// self-hosted URL must be an http(s) URL, as IFRAMELY_URL's IsUrl check
// requires.
func (c Config) Enabled() bool {
	base := c.baseURL()
	if base == DefaultURL {
		return c.APIKey != ""
	}
	u, err := url.Parse(base)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// baseURL is URL without a trailing slash, or DefaultURL when it is unset.
func (c Config) baseURL() string {
	return strings.TrimSuffix(cmp.Or(c.URL, DefaultURL), "/")
}

// provider unfurls URLs with Iframely's API at apiURL.
type provider struct {
	cfg    Config
	apiURL string
}

// Provider returns the unfurl provider, or nil when the plugin is off.
func Provider(cfg Config) *links.UnfurlProvider {
	if !cfg.Enabled() {
		return nil
	}
	if cfg.Client == nil {
		cfg.Client = fetch.NewClient(fetch.Options{Timeout: 10 * time.Second})
	}

	// The cloud service needs the /api path, a self-hosted one does not.
	p := &provider{cfg: cfg, apiURL: cfg.baseURL()}
	if p.apiURL == DefaultURL {
		p.apiURL = DefaultURL + "/api"
	}
	return &links.UnfurlProvider{Name: "Iframely", Unfurl: p.unfurl, CacheExpiry: 24 * time.Hour, Fallback: true}
}

// resource is the part of Iframely's response that unfurls read.
type resource struct {
	URL  string `json:"url"`
	Meta struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Site        string `json:"site"`
	} `json:"meta"`

	// Links are grouped by rel, unless a self-hosted Iframely is set not
	// to group them; they are read with groupedLinks.
	Links json.RawMessage `json:"links"`

	// Error and Status are set when Iframely could not fetch the URL.
	Error  string `json:"error"`
	Status int    `json:"status"`
}

// groupedLinks are the grouped links of a resource that unfurls read.
type groupedLinks struct {
	Thumbnail []struct {
		Href string `json:"href"`
	} `json:"thumbnail"`
	Icon []struct {
		Href string `json:"href"`
	} `json:"icon"`
}

// requestResource is Iframely.requestResource.
func (p *provider) requestResource(ctx context.Context, raw string) (resource, error) {
	var out resource
	endpoint := p.apiURL + "/iframely?url=" + url.QueryEscape(raw) + "&api_key=" + url.QueryEscape(p.cfg.APIKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return out, err
	}
	res, err := p.cfg.Client.Do(req)
	if err != nil {
		// The request URL holds the API key, so it is left out of the
		// error, which is logged.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			return out, fmt.Errorf("%s %s: %w", urlErr.Op, p.apiURL, urlErr.Err)
		}
		return out, err
	}
	defer res.Body.Close()
	body := io.LimitReader(res.Body, maxResponse)
	err = json.NewDecoder(body).Decode(&out)
	_, _ = io.Copy(io.Discard, body)
	return out, err
}

func (p *provider) unfurl(ctx context.Context, app core.App, raw string, _ *policy.Actor) (links.Unfurl, error) {
	data, err := p.requestResource(ctx, raw)
	if err != nil {
		// Failures of the external Iframely service are logged, not
		// reported.
		app.Logger().Warn("Error fetching data from Iframely", "url", raw, "error", err)
		return nil, &links.UnfurlError{Message: err.Error()}
	}

	// Iframely also reports errors in the body.
	if data.Error != "" {
		var expiry time.Duration
		if isPermanentError(data.Status) {
			expiry = 24 * time.Hour
		}
		return nil, &links.UnfurlError{Message: data.Error, CacheExpiry: expiry}
	}

	// Ungrouped links, a list, have no thumbnail or icon to read, as in
	// Node, so the resource still unfurls without them.
	var l groupedLinks
	_ = json.Unmarshal(data.Links, &l)
	thumbnail, favicon := "", ""
	if len(l.Thumbnail) > 0 {
		thumbnail = l.Thumbnail[0].Href
	}
	if data.Meta.Site == "Figma" {
		favicon = p.cfg.CDNURL + "/images/figma.png"
	} else if len(l.Icon) > 0 {
		favicon = l.Icon[0].Href
	}
	return links.Unfurl{
		"type":         present.UnfurlTypeURL,
		"url":          data.URL,
		"title":        data.Meta.Title,
		"description":  data.Meta.Description,
		"thumbnailUrl": thumbnail,
		"faviconUrl":   favicon,
	}, nil
}

// isPermanentError is Iframely.isPermanentError: whether an error status
// in Iframely's response will be the same next time, such as a private or
// missing page.
func isPermanentError(status int) bool {
	return status >= 400 && status < 500 && !slices.Contains([]int{408, 418, 429}, status)
}
