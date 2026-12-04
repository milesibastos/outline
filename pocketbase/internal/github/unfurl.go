package github

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// resource is a GitHub URL that unfurls: an issue or pull request of a
// repository, or a project of an organization or user.
type resource struct {
	Type  string // present.UnfurlTypeIssue, UnfurlTypePR or UnfurlTypeProject
	Owner string
	Repo  string
	ID    int64

	// OwnerType is "orgs" or "users", for projects.
	OwnerType string
}

// parseURL is GitHub.parseUrl: the resource a github.com URL is, or nil.
func parseURL(raw string) *resource {
	// Host names are case-insensitive, and URL lowercases them in Node.
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Hostname(), "github.com") {
		return nil
	}
	parts := strings.Split(u.Path, "/")
	part := func(i int) string {
		if i < len(parts) {
			return parts[i]
		}
		return ""
	}
	id, err := strconv.ParseInt(part(4), 10, 64)
	if err != nil {
		return nil
	}

	// /orgs/{org}/projects/{number} or /users/{user}/projects/{number}.
	if (part(1) == "orgs" || part(1) == "users") && part(3) == "projects" {
		if part(2) == "" {
			return nil
		}
		return &resource{Type: present.UnfurlTypeProject, Owner: part(2), OwnerType: part(1), ID: id}
	}

	// /{owner}/{repo}/issues/{number} or /{owner}/{repo}/pull(s)/{number}.
	var typ string
	switch part(3) {
	case "issue", "issues":
		typ = present.UnfurlTypeIssue
	case "pull", "pulls":
		typ = present.UnfurlTypePR
	default:
		return nil
	}
	return &resource{Type: typ, Owner: part(1), Repo: part(2), ID: id}
}

// colorForStatus is GitHubUtils.getColorForStatus.
func colorForStatus(status string, draftPR bool) string {
	switch status {
	case "open":
		if draftPR {
			return "#848d97"
		}
		return "#238636"
	case "done":
		return "#a371f7"
	case "closed":
		return "#f85149"
	case "completed", "merged":
		return "#8250df"
	}
	return "#848d97"
}

// unfurl is GitHub.unfurl: a GitHub issue, pull request or project, read
// with the team's installation, preferring the one on the resource's owner.
func (p *Plugin) unfurl(ctx context.Context, app core.App, raw string, actor *policy.Actor) (links.Unfurl, error) {
	r := parseURL(raw)
	if r == nil || actor == nil {
		return nil, nil
	}

	// GitHub logins are case-insensitive, so a URL may spell the owner
	// differently from the installation's account.
	integration := &core.Record{}
	err := app.RecordQuery(integrations.Collection).
		AndWhere(dbx.HashExp{"service": Service, "type": policy.IntegrationTypeEmbed, "teamId": actor.TeamID(), "deletedAt": ""}).
		OrderBy("CASE WHEN lower(json_extract([[settings]], '$.github.installation.account.name')) = lower({:owner}) THEN 0 ELSE 1 END").
		Bind(dbx.Params{"owner": r.Owner}).
		Limit(1).One(integration)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	token, err := p.gh.installationToken(ctx, installationID(integration))
	if err != nil {
		return nil, fetchFailed(app, err)
	}
	if r.Type == present.UnfurlTypeProject {
		return p.unfurlProject(ctx, app, token, r)
	}
	unfurl, err := p.unfurlIssue(ctx, token, r)
	if err != nil {
		return nil, fetchFailed(app, err)
	}
	return unfurl, nil
}

// fetchFailed logs a failure to read a resource from GitHub, and returns it
// as an UnfurlError, which is cached.
func fetchFailed(app core.App, err error) error {
	app.Logger().Warn("Failed to fetch resource from GitHub", "error", err)
	return &links.UnfurlError{Message: err.Error()}
}

// user is the author of an issue or pull request.
type user struct {
	Login     string `json:"login"`
	AvatarURL string `json:"avatar_url"`
}

// unfurlIssue reads an issue or pull request, with the text of its body.
func (p *Plugin) unfurlIssue(ctx context.Context, token string, r *resource) (links.Unfurl, error) {
	kind := "issues"
	if r.Type == present.UnfurlTypePR {
		kind = "pulls"
	}
	var data struct {
		HTMLURL     string  `json:"html_url"`
		Number      int64   `json:"number"`
		Title       string  `json:"title"`
		Body        *string `json:"body"`
		BodyText    *string `json:"body_text"`
		User        user    `json:"user"`
		State       string  `json:"state"`
		StateReason string  `json:"state_reason"`
		Merged      bool    `json:"merged"`
		Draft       bool    `json:"draft"`
		CreatedAt   string  `json:"created_at"`
		Labels      []struct {
			Name  string `json:"name"`
			Color string `json:"color"`
		} `json:"labels"`
	}
	path := fmt.Sprintf("/repos/%s/%s/%s/%d", url.PathEscape(r.Owner), url.PathEscape(r.Repo), kind, r.ID)
	if err := p.gh.send(ctx, http.MethodGet, path, token, mediaText, nil, &data); err != nil {
		return nil, err
	}
	author := data.User
	id := "#" + strconv.FormatInt(data.Number, 10)

	if r.Type == present.UnfurlTypeIssue {
		state := data.State
		if state == "closed" {
			state = "canceled"
			if data.StateReason == "completed" {
				state = "completed"
			}
		}
		labels := make([]map[string]any, len(data.Labels))
		for i, l := range data.Labels {
			labels[i] = map[string]any{"name": l.Name, "color": "#" + l.Color}
		}
		return links.Unfurl{
			"type":        present.UnfurlTypeIssue,
			"url":         data.HTMLURL,
			"id":          id,
			"title":       data.Title,
			"description": data.BodyText,
			"author":      map[string]any{"name": author.Login, "avatarUrl": author.AvatarURL},
			"labels":      labels,
			"state":       map[string]any{"name": state, "color": colorForStatus(state, false)},
			"createdAt":   data.CreatedAt,
		}, nil
	}

	state := data.State
	if data.Merged {
		state = "merged"
	}
	return links.Unfurl{
		"type":        present.UnfurlTypePR,
		"url":         data.HTMLURL,
		"id":          id,
		"title":       data.Title,
		"description": data.Body,
		"author":      map[string]any{"name": author.Login, "avatarUrl": author.AvatarURL},
		"state":       map[string]any{"name": state, "color": colorForStatus(state, data.Draft), "draft": data.Draft},
		"createdAt":   data.CreatedAt,
	}, nil
}

// unfurlProject reads a ProjectV2 with the GraphQL API.
func (p *Plugin) unfurlProject(ctx context.Context, app core.App, token string, r *resource) (links.Unfurl, error) {
	field := "user"
	if r.OwnerType == "orgs" {
		field = "organization"
	}
	query := `query($login: String!, $number: Int!) {
      ` + field + `(login: $login) {
        projectV2(number: $number) {
          number
          title
          shortDescription
          url
          createdAt
          closed
        }
      }
    }`
	var data map[string]*struct {
		ProjectV2 *struct {
			Number           int64   `json:"number"`
			Title            string  `json:"title"`
			ShortDescription *string `json:"shortDescription"`
			URL              string  `json:"url"`
			CreatedAt        string  `json:"createdAt"`
			Closed           bool    `json:"closed"`
		} `json:"projectV2"`
	}
	notFound := &links.UnfurlError{Message: "Resource not found"}
	if err := p.gh.graphql(ctx, token, query, map[string]any{"login": r.Owner, "number": r.ID}, &data); err != nil {
		app.Logger().Warn("Failed to fetch project from GitHub", "error", err)
		return nil, notFound
	}
	owner := data[field]
	if owner == nil || owner.ProjectV2 == nil {
		return nil, notFound
	}
	project := owner.ProjectV2
	state := "open"
	if project.Closed {
		state = "completed"
	}
	color := colorForStatus(state, false)
	return links.Unfurl{
		"type":        present.UnfurlTypeProject,
		"url":         project.URL,
		"id":          "#" + strconv.FormatInt(project.Number, 10),
		"name":        project.Title,
		"color":       color,
		"description": project.ShortDescription,
		"lead":        nil,
		"state":       map[string]any{"type": state, "name": state, "color": color},
		"labels":      []any{},
		"createdAt":   project.CreatedAt,
		"targetDate":  nil,
	}, nil
}
