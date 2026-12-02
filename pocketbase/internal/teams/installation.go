package teams

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"time"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Version is the Outline release this server ports, the version in the
// root package.json (getVersion).
const Version = "1.13.0"

// dockerHubTags lists Outline's image tags, newest first.
var dockerHubTags = "https://hub.docker.com/v2/repositories/outlinewiki/outline/tags?name=&ordering=last_updated&page_size=100"

// versionClient fetches the tags. Docker Hub can be slow or unreachable
// from an isolated network, so it gives up quickly.
var versionClient = &http.Client{Timeout: 10 * time.Second}

// releaseVersion matches "N.N.N", or "version-N.N.N" for tags before
// v0.56.0 (isFullReleaseVersion).
var releaseVersion = regexp.MustCompile(`^(version-)?\d+\.\d+\.\d+$`)

// installationInfo is installation.info.
func (h *handlers) installationInfo(r *service.Request, _ api.Body) error {
	latest, behind := versionInfo(r, Version)
	return api.OK(r.E, map[string]any{
		"data": map[string]any{
			"version":        Version,
			"latestVersion":  latest,
			"versionsBehind": behind,
		},
		"policies": []any{},
	})
}

// maxTagPages bounds how many pages of tags versionInfo reads looking for
// the current version, and maxTagPageSize the size of each.
const (
	maxTagPages    = 10
	maxTagPageSize = 1 << 20
)

// versionInfo is getVersionInfo: the latest release on Docker Hub and how
// many releases the current one is behind it, or the current version and -1
// when that is unknown.
func versionInfo(r *service.Request, current string) (latest string, behind int) {
	var versions []string
	next := dockerHubTags
	for pages := 0; next != "" && pages < maxTagPages; pages++ {
		page, err := fetchTags(r, next)
		if err != nil {
			r.E.App.Logger().Warn("Failed to fetch version information from Docker Hub. This is expected in isolated environments.",
				"currentVersion", current, "error", err)
			return current, -1
		}
		for _, t := range page.Results {
			if releaseVersion.MatchString(t.Name) {
				versions = append(versions, t.Name)
			}
		}
		if i := slices.Index(versions, current); i >= 0 {
			return versions[0], i
		}

		// Only pages on the tags URL's own host are followed.
		next = ""
		if page.Next != "" && sameOrigin(page.Next, dockerHubTags) {
			next = page.Next
		}
	}
	if len(versions) == 0 {
		return current, -1
	}
	return versions[0], -1
}

// sameOrigin reports whether two URLs share their scheme and host.
func sameOrigin(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	return errA == nil && errB == nil && ua.Scheme == ub.Scheme && ua.Host == ub.Host
}

type tagsPage struct {
	Results []struct {
		Name string `json:"name"`
	} `json:"results"`
	Next string `json:"next"`
}

func fetchTags(r *service.Request, tagsURL string) (*tagsPage, error) {
	req, err := http.NewRequestWithContext(r.E.Request.Context(), http.MethodGet, tagsURL, nil)
	if err != nil {
		return nil, err
	}
	res, err := versionClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("docker hub: %s", res.Status)
	}
	page := &tagsPage{}
	return page, json.NewDecoder(io.LimitReader(res.Body, maxTagPageSize)).Decode(page)
}
