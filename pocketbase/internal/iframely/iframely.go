// Package iframely ports the Iframely plugin (plugins/iframely/server): it
// unfurls any external URL through Iframely's API, after every other
// unfurl provider.
package iframely

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// DefaultURL is Iframely's cloud service.
const DefaultURL = "https://iframe.ly"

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
	return Config{URL: os.Getenv("IFRAMELY_URL"), APIKey: os.Getenv("IFRAMELY_API_KEY"), CDNURL: cdnURL}
}

// Enabled reports whether the plugin is configured: the cloud service
// with an API key, or a self-hosted Iframely, which needs none.
func (c Config) Enabled() bool {
	return c.APIKey != "" || cmp.Or(c.URL, DefaultURL) != DefaultURL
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
	p := &provider{cfg: cfg, apiURL: cfg.URL}
	if cfg.URL == "" || cfg.URL == DefaultURL {
		p.apiURL = DefaultURL + "/api"
	}
	return &links.UnfurlProvider{Name: "Iframely", Unfurl: p.unfurl, CacheExpiry: 24 * time.Hour, Fallback: true}
}

// maxResponse bounds the response read from Iframely.
const maxResponse = 1 << 20

// provider unfurls URLs with Iframely's API at apiURL.
type provider struct {
	cfg    Config
	apiURL string
}

// resource is the part of Iframely's response that unfurls read.
type resource struct {
	URL  string `json:"url"`
	Meta struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Site        string `json:"site"`
	} `json:"meta"`
	Links struct {
		Thumbnail []struct {
			Href string `json:"href"`
		} `json:"thumbnail"`
		Icon []struct {
			Href string `json:"href"`
		} `json:"icon"`
	} `json:"links"`

	// Error and Status are set when Iframely could not fetch the URL.
	Error  string `json:"error"`
	Status int    `json:"status"`
}

// requestResource is Iframely.requestResource.
func (p *provider) requestResource(ctx context.Context, raw string) (resource, error) {
	var out resource
	endpoint := p.apiURL + "/iframely?url=" + url.QueryEscape(raw) + "&api_key=" + p.cfg.APIKey
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return out, p.withoutKey(err)
	}
	res, err := p.cfg.Client.Do(req)
	if err != nil {
		return out, p.withoutKey(err)
	}
	defer res.Body.Close()
	body := io.LimitReader(res.Body, maxResponse)
	err = json.NewDecoder(body).Decode(&out)
	_, _ = io.Copy(io.Discard, body)
	return out, err
}

// withoutKey leaves the query out of the URL in err, as it holds the API
// key, so that the error can be logged.
func (p *provider) withoutKey(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		urlErr.URL = p.apiURL + "/iframely"
	}
	return err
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

	thumbnail, favicon := "", ""
	if len(data.Links.Thumbnail) > 0 {
		thumbnail = data.Links.Thumbnail[0].Href
	}
	if data.Meta.Site == "Figma" {
		favicon = p.cfg.CDNURL + "/images/figma.png"
	} else if len(data.Links.Icon) > 0 {
		favicon = data.Links.Icon[0].Href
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
