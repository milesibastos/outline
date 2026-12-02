package teams

import (
	"encoding/json"
	"net/http"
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

// versionInfo is getVersionInfo: the latest release on Docker Hub and how
// many releases the current one is behind it, or the current version and -1
// when that is unknown.
func versionInfo(r *service.Request, current string) (latest string, behind int) {
	var versions []string
	next := dockerHubTags
	for next != "" {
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
		if latest == "" && len(versions) > 0 {
			latest = versions[0]
		}
		if i := slices.Index(versions, current); i >= 0 {
			return latest, i
		}
		next = page.Next
	}
	if latest == "" {
		latest = current
	}
	return latest, -1
}

type tagsPage struct {
	Results []struct {
		Name string `json:"name"`
	} `json:"results"`
	Next string `json:"next"`
}

func fetchTags(r *service.Request, url string) (*tagsPage, error) {
	req, err := http.NewRequestWithContext(r.E.Request.Context(), http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := versionClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	page := &tagsPage{}
	return page, json.NewDecoder(res.Body).Decode(page)
}
