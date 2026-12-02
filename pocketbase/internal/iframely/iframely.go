// Package iframely ports the Iframely plugin (plugins/iframely/server): it
// unfurls any external URL through Iframely's API, after every other
// unfurl provider.
package iframely

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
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

// ConfigFromEnv reads the Node server's environment variables.
func ConfigFromEnv() Config {
	return Config{
		URL:    os.Getenv("IFRAMELY_URL"),
		APIKey: os.Getenv("IFRAMELY_API_KEY"),
		CDNURL: strings.TrimSuffix(os.Getenv("CDN_URL"), "/"),
	}
}

// Enabled reports whether the plugin is configured: the cloud service
// with an API key, or a self-hosted Iframely, which needs none.
func (c Config) Enabled() bool {
	if c.URL == "" || c.URL == DefaultURL {
		return c.APIKey != ""
	}
	return true
}

// Provider returns the unfurl provider, or nil when the plugin is off. It
// goes last, after the providers of specific services.
func Provider(cfg Config) *links.UnfurlProvider {
	if !cfg.Enabled() {
		return nil
	}
	cfg.URL = cmp.Or(cfg.URL, DefaultURL)
	if cfg.Client == nil {
		cfg.Client = fetch.NewClient(fetch.Options{Timeout: 10 * time.Second})
	}
	return &links.UnfurlProvider{
		Name:        "Iframely",
		Unfurl:      cfg.unfurl,
		CacheExpiry: 24 * time.Hour,
	}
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
	Error  any `json:"error"`
	Status any `json:"status"`
}

// requestResource is Iframely.requestResource: the cloud service needs
// the /api path, a self-hosted one does not. A failed request is returned
// as an error resource.
func (c Config) requestResource(ctx context.Context, app core.App, raw string) resource {
	apiURL := c.URL
	if c.URL == DefaultURL {
		apiURL += "/api"
	}
	endpoint := fmt.Sprintf("%s/iframely?url=%s&api_key=%s", apiURL, url.QueryEscape(raw), c.APIKey)
	var out resource
	err := func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		res, err := c.Client.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		return json.NewDecoder(res.Body).Decode(&out)
	}()
	if err != nil {
		// Failures of the external Iframely service are logged, not
		// reported.
		app.Logger().Warn("Error fetching data from Iframely", "url", raw, "error", err)
		return resource{Error: err.Error()}
	}
	return out
}

func (c Config) unfurl(ctx context.Context, app core.App, raw string, _ *policy.Actor) (links.Unfurl, error) {
	data := c.requestResource(ctx, app, raw)

	// Besides failed requests, Iframely reports errors in the body.
	if data.Error != nil {
		var expiry time.Duration
		if isPermanentError(data.Status) {
			expiry = 24 * time.Hour
		}
		return nil, &links.UnfurlError{Message: fmt.Sprint(data.Error), CacheExpiry: expiry}
	}

	thumbnail, favicon := "", ""
	if len(data.Links.Thumbnail) > 0 {
		thumbnail = data.Links.Thumbnail[0].Href
	}
	if data.Meta.Site == "Figma" {
		favicon = c.CDNURL + "/images/figma.png"
	} else if len(data.Links.Icon) > 0 {
		favicon = data.Links.Icon[0].Href
	}
	return links.Unfurl{
		"type":         links.TypeURL,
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
func isPermanentError(status any) bool {
	s, ok := status.(float64)
	return ok && s >= 400 && s < 500 && !slices.Contains([]float64{408, 418, 429}, s)
}
