package gitlab

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// What plugins/gitlab/shared/GitLabUtils.ts shares with the web app.

// defaultURL is GitLabUtils.defaultGitlabUrl.
const defaultURL = "https://gitlab.com"

// defaultLabelColor colors labels GitLab gives no color.
const defaultLabelColor = "#6B7280"

// settingsPath is GitLabUtils.url, the GitLab settings page.
const settingsPath = "/settings/integrations/gitlab"

// nonceCookie holds the nonce gitlab.connect put in the OAuth state
// (GitLabOAuthNonceCookie).
const nonceCookie = "gitlabOAuthNonce"

// callbackPath is where GitLab sends the user back.
const callbackPath = "/api/gitlab.callback"

// errorURL is GitLabUtils.errorUrl.
func errorURL(reason string) string { return integrations.SettingsError(settingsPath, reason) }

// oauthState is OAuthState in GitLabUtils.ts.
type oauthState struct {
	TeamID string `json:"teamId"`
	Nonce  string `json:"nonce"`
}

// oauthURL is GitLabUtils.getOauthUrl: the OAuth endpoints of the instance.
func oauthURL(instance string) string {
	if instance == "" {
		instance = defaultURL
	}
	return instance + "/oauth"
}

// authURL is GitLabUtils.authUrl: where gitlab.connect sends the user to
// authorize the app on the instance.
func authURL(state oauthState, appURL, instance, clientID string) string {
	raw, _ := json.Marshal(state)
	q := url.Values{
		"client_id":     {clientID},
		"redirect_uri":  {appURL + callbackPath},
		"response_type": {"code"},
		"state":         {string(raw)},
		"scope":         {"read_api read_user"},
	}
	return oauthURL(instance) + "/authorize?" + q.Encode()
}

// Scopes of a resource: a project's, or a group's (epics).
const scopeGroup = "group"

// resource is a GitLab URL that unfurls (the result of GitLabUtils.parseUrl).
type resource struct {
	Type  string // present.UnfurlTypeIssue, UnfurlTypePR or UnfurlTypeProject
	Owner string

	// Repo is empty for group resources.
	Repo string

	// Scope is scopeGroup for epics, which belong to a group.
	Scope string

	// ID is the iid of an issue, epic or merge request.
	ID int64
}

// separator splits a namespace from the resource in GitLab's paths.
const separator = "/-/"

// resourceTypes are the types of the path segments after separator, by
// scope. Group-scoped work items are epics, which are shown as issues.
var resourceTypes = map[string]map[string]string{
	"issues":         {"project": present.UnfurlTypeIssue},
	"merge_requests": {"project": present.UnfurlTypePR},
	"work_items":     {"project": present.UnfurlTypeIssue, scopeGroup: present.UnfurlTypeIssue},
	"epics":          {scopeGroup: present.UnfurlTypeIssue},
}

// systemPaths are top-level paths of GitLab that are not namespaces.
var systemPaths = []string{"explore", "help", "admin", "dashboard", "users", "groups", "projects", "snippets", "search", "-"}

// parseURL is GitLabUtils.parseUrl: the resource a URL of the instance
// (gitlab.com when empty) is, or nil.
func parseURL(raw, instance string) *resource {
	if instance == "" {
		instance = defaultURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil
	}

	// Host names are case-insensitive, as the URL parser of Node lowercases
	// them.
	base, err := url.Parse(instance)
	if err != nil || !strings.EqualFold(u.Hostname(), base.Hostname()) {
		return nil
	}

	path := u.EscapedPath()
	i := strings.Index(path, separator)

	// A project URL, such as /owner/repo.
	if i == -1 {
		parts := nonEmpty(strings.Split(path, "/"))
		if len(parts) < 2 || slices.Contains(systemPaths, parts[0]) {
			return nil
		}
		return &resource{Type: present.UnfurlTypeProject, Owner: strings.Join(parts[:len(parts)-1], "/"), Repo: parts[len(parts)-1]}
	}

	// Such as /owner/repo/-/issues/123 or /groups/owner/-/work_items/123.
	namespace := nonEmpty(strings.Split(path[:i], "/"))
	rest := strings.Split(path[i+len(separator):], "/")
	segment, resourceID := rest[0], ""
	if len(rest) > 1 {
		resourceID = rest[1]
	}
	scope := "project"
	if len(namespace) > 0 && namespace[0] == "groups" {
		scope = scopeGroup
		namespace = namespace[1:]
	}
	typ := resourceTypes[segment][scope]
	if typ == "" {
		return nil
	}

	// List views carry the id in a base64-encoded show parameter instead.
	var id int64
	if show := u.Query().Get("show"); show != "" {
		id = parseShowParam(show)
	} else {
		id, _ = strconv.ParseInt(resourceID, 10, 64)
	}
	if id == 0 {
		return nil
	}
	r := &resource{Type: typ, ID: id}
	if scope == scopeGroup {
		r.Scope = scopeGroup
	} else if len(namespace) > 0 {
		r.Repo = namespace[len(namespace)-1]
		namespace = namespace[:len(namespace)-1]
	}
	r.Owner = strings.Join(namespace, "/")
	if r.Owner == "" {
		return nil
	}
	return r
}

func nonEmpty(parts []string) []string {
	return slices.DeleteFunc(parts, func(s string) bool { return s == "" })
}

// parseShowParam reads the iid in a list view's show parameter: base64
// JSON, which may be URL encoded once more. That decoding keeps a "+", one
// of base64's characters, as decodeURIComponent does.
func parseShowParam(show string) int64 {
	if s, err := url.PathUnescape(show); err == nil {
		show = s
	}
	raw, err := base64.StdEncoding.DecodeString(show)
	if err != nil {
		return 0
	}
	var v struct {
		IID json.RawMessage `json:"iid"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.Trim(string(v.IID), `"`), 10, 64)
	return n
}

// colorForStatus is GitLabUtils.getColorForStatus.
func colorForStatus(status string, draftMR bool) string {
	switch status {
	case "opened":
		if draftMR {
			return "#848d97"
		}
		return "#1f75cb"
	case "done":
		return "#a371f7"
	case "closed":
		return "#f85149"
	case "merged":
		return "#8250df"
	}
	return "#848d97"
}

// projectColors is the palette of GitLabUtils.getColorForProject.
var projectColors = []string{"#e05842", "#a972cc", "#5b6abf", "#3e8fda", "#42a68c", "#e67e3c", "#7e7e7e"}

// colorForProject is GitLabUtils.getColorForProject.
func colorForProject(id int64) string { return projectColors[id%int64(len(projectColors))] }

// colorForVisibility is GitLabUtils.getColorForVisibility.
func colorForVisibility(visibility string) string {
	switch visibility {
	case "public":
		return "#1f75cb"
	case "internal":
		return "#f8ae1a"
	}
	return "#848d97"
}

// maxDescriptionLength is the length descriptions are cut to.
const maxDescriptionLength = 10_000

var (
	comment         = regexp.MustCompile(`<!--[\s\S]*?-->`)
	frontMatter     = regexp.MustCompile(`^---\r?\n[\s\S]*?\r?\n---\r?\n?`)
	frontMatterOpen = regexp.MustCompile(`^---\r?\n`)
	frontMatterDone = regexp.MustCompile(`^---\r?\n[\s\S]*?\r?\n---`)
	markdownRules   = []struct {
		re   *regexp.Regexp
		with string
	}{
		// Collapsible sections: their summary and content.
		{regexp.MustCompile(`(?i)<details>\s*<summary>([\s\S]*?)</summary>([\s\S]*?)</details>`), "**${1}**\n${2}"},

		// Table of contents markers. A line may end with "\r\n", where the
		// multiline $ of JavaScript, unlike Go's, matches before the "\r",
		// which stays.
		{regexp.MustCompile(`\[\[_TOC_\]\]`), ""},
		{regexp.MustCompile(`(?m)^\[TOC\](\r?)$`), "${1}"},

		// Inline diffs.
		{regexp.MustCompile(`\{\+([\s\S]*?)\+\}`), "${1}"},
		{regexp.MustCompile(`\[-([\s\S]*?)-\]`), "~~${1}~~"},

		// Multiline blockquotes.
		{regexp.MustCompile(`(?m)^>>>\s*$`), ""},

		// Footnote definitions, then references.
		{regexp.MustCompile(`(?m)^\[\^[^\]]+\]:\s+.*$`), ""},
		{regexp.MustCompile(`\[\^([^\]]+)\]`), ""},

		// Include directives, which may end with "\r\n" too.
		{regexp.MustCompile(`(?m)^::include\{[^}]*\}(\r?)$`), "${1}"},

		// Blank lines the removals left.
		{regexp.MustCompile(`\n{3,}`), "\n\n"},
	}
)

// sanitizeMarkdown is GitLabUtils.sanitizeGitLabMarkdown: GitLab Markdown
// without the syntax the editor does not support, cut to
// maxDescriptionLength characters, or nil when nothing is left.
func sanitizeMarkdown(text string) *string {
	if text == "" {
		return nil
	}
	result := text
	if cut := runeOffset(text, maxDescriptionLength); cut < len(text) {
		result = text[:cut]

		// Drop a comment or front matter block the cut left open.
		if open := strings.LastIndex(result, "<!--"); open > strings.LastIndex(result, "-->") {
			result = result[:open]
		}
		if frontMatterOpen.MatchString(result) && !frontMatterDone.MatchString(result) {
			return nil
		}
	}

	// Strip comments until none is left, as overlapping ones such as
	// "<!<!-- x -->-- -->" leave another after one pass.
	for {
		next := comment.ReplaceAllString(result, "")
		if next == result {
			break
		}
		result = next
	}
	result = frontMatter.ReplaceAllString(result, "")
	for _, r := range markdownRules {
		result = r.re.ReplaceAllString(result, r.with)
	}
	result = strings.TrimSpace(result)
	if result == "" {
		return nil
	}
	return &result
}

// runeOffset is the byte offset of the nth rune of s, or len(s).
func runeOffset(s string, n int) int {
	for i := range s {
		if n == 0 {
			return i
		}
		n--
	}
	return len(s)
}
