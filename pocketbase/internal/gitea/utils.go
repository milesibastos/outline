package gitea

import (
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// What plugins/gitea/shared/GiteaUtils.ts shares with the web app.

// defaultLabelColor colors labels Gitea gives no color.
const defaultLabelColor = "#6B7280"

// settingsPath is GiteaUtils.url, the Gitea settings page.
const settingsPath = "/settings/integrations/gitea"

// nonceCookie holds the nonce gitea.connect put in the OAuth state
// (GiteaOAuthNonceCookie).
const nonceCookie = "giteaOAuthNonce"

// callbackPath is where Gitea sends the user back.
const callbackPath = "/api/gitea.callback"

// scopes are the scopes the app asks for (GiteaUtils.scopes).
var scopes = []string{"read:user", "read:organization", "read:repository", "read:issue"}

// oauthState is OAuthState in GiteaUtils.ts.
type oauthState struct {
	TeamID string `json:"teamId"`
	Nonce  string `json:"nonce"`
}

// authURL is GiteaUtils.authUrl: where gitea.connect sends the user to
// authorize the app on the instance.
func authURL(state oauthState, appURL, instance, clientID string) string {
	raw, _ := json.Marshal(state)
	q := url.Values{
		"client_id":     {clientID},
		"redirect_uri":  {appURL + callbackPath},
		"response_type": {"code"},
		"state":         {string(raw)},
		"scope":         {strings.Join(scopes, " ")},
	}
	return instance + "/login/oauth/authorize?" + q.Encode()
}

// resource is a Gitea URL that unfurls (GiteaResource).
type resource struct {
	Type        string // present.UnfurlTypeIssue, UnfurlTypePR or UnfurlTypeProject
	Owner, Repo string
	// ID is the number of an issue or pull request.
	ID int64
}

// systemPaths are top-level paths of Gitea that are not owners.
var systemPaths = []string{"-", ".well-known", "admin", "api", "assets", "attachments", "avatars", "explore", "issues", "login", "milestones", "notifications", "org", "pulls", "repo", "user"}

// pathParts is GiteaUtils.pathParts: the segments of the URL's path below
// the instance's, which may be served from a sub-path, or nil when the URL
// is not on the instance.
func pathParts(u *url.URL, instance string) []string {
	base, err := url.Parse(instance)
	if err != nil || u.Host != base.Host {
		return nil
	}
	path := u.EscapedPath()
	basePath := strings.TrimRight(base.EscapedPath(), "/")
	if basePath != "" && !strings.HasPrefix(path, basePath+"/") {
		return nil
	}
	return slices.DeleteFunc(strings.Split(path[len(basePath):], "/"), func(s string) bool { return s == "" })
}

// parseURL is GiteaUtils.parseUrl: the resource a URL of the instance is,
// or nil.
func parseURL(raw, instance string) *resource {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil
	}
	parts := pathParts(u, instance)
	if len(parts) < 2 || slices.Contains(systemPaths, parts[0]) {
		return nil
	}
	r := &resource{Owner: parts[0], Repo: parts[1]}

	// A repository URL, such as /owner/repo.
	if len(parts) == 2 {
		r.Type = present.UnfurlTypeProject
		return r
	}

	// Such as /owner/repo/issues/123 or /owner/repo/pulls/123.
	switch parts[2] {
	case "issues":
		r.Type = present.UnfurlTypeIssue
	case "pulls":
		r.Type = present.UnfurlTypePR
	default:
		return nil
	}
	if len(parts) < 4 {
		return nil
	}
	r.ID, err = strconv.ParseInt(parts[3], 10, 64)
	if err != nil || r.ID <= 0 {
		return nil
	}
	return r
}

// colorForStatus is GiteaUtils.getColorForStatus.
func colorForStatus(status string, draft bool) string {
	switch status {
	case "open":
		if draft {
			return "#848d97"
		}
		return "#21ba45"
	case "closed":
		return "#db2828"
	case "merged":
		return "#a333c8"
	}
	return "#848d97"
}

// repositoryColors is the palette of GiteaUtils.getColorForRepository.
var repositoryColors = []string{"#e05842", "#a972cc", "#5b6abf", "#3e8fda", "#42a68c", "#e67e3c", "#7e7e7e"}

// colorForRepository is GiteaUtils.getColorForRepository.
func colorForRepository(id int64) string { return repositoryColors[id%int64(len(repositoryColors))] }

// colorForVisibility is GiteaUtils.getColorForVisibility.
func colorForVisibility(visibility string) string {
	switch visibility {
	case "public":
		return "#21ba45"
	case "internal":
		return "#f8ae1a"
	}
	return "#848d97"
}

// normalizeColor is GiteaUtils.normalizeColor: a label's color with its
// leading hash.
func normalizeColor(color string) string {
	switch {
	case color == "":
		return defaultLabelColor
	case strings.HasPrefix(color, "#"):
		return color
	}
	return "#" + color
}
