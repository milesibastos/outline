package linear

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// apiURL is Linear's API, whose OAuth endpoints are LinearUtils.tokenUrl
// and revokeUrl.
const apiURL = "https://api.linear.app"

// The Linear SDK reads labels and workflow states page by page. A page of
// 250, the API's largest, holds them all in practice.
const pageSize = 250

// oauthAccess is Linear.oauthAccess: the token for the code of the
// callback.
func (p *Plugin) oauthAccess(ctx context.Context, code string) (*integrations.TokenResponse, error) {
	return p.api.RequestToken(ctx, p.cfg.APIURL+"/oauth/token", url.Values{
		"code":          {code},
		"client_id":     {p.cfg.ClientID},
		"client_secret": {p.cfg.ClientSecret},
		"redirect_uri":  {p.deps.Auth.URL + callbackPath},
		"grant_type":    {"authorization_code"},
	}, nil)
}

// refreshToken is Linear.refreshToken.
func (p *Plugin) refreshToken(ctx context.Context, refreshToken string) (*integrations.TokenResponse, error) {
	return p.api.RequestToken(ctx, p.cfg.APIURL+"/oauth/token", url.Values{
		"refresh_token": {refreshToken},
		"client_id":     {p.cfg.ClientID},
		"client_secret": {p.cfg.ClientSecret},
		"grant_type":    {"refresh_token"},
	}, nil)
}

// revokeAccess is Linear.revokeAccess.
func (p *Plugin) revokeAccess(ctx context.Context, token string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.APIURL+"/oauth/revoke", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := p.api.HTTP.Do(req)
	if err != nil {
		return err
	}
	return res.Body.Close()
}

func (p *Plugin) graphql(ctx context.Context, token, query string, variables map[string]any, out any) error {
	return p.api.GraphQL(ctx, p.cfg.APIURL+"/graphql", token, query, variables, out)
}

// organization is the workspace the token is for.
type organization struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	URLKey  string  `json:"urlKey"`
	LogoURL *string `json:"logoUrl"`
}

// installedWorkspace is Linear.getInstalledWorkspace.
func (p *Plugin) installedWorkspace(ctx context.Context, token string) (*organization, error) {
	var data struct {
		Organization organization `json:"organization"`
	}
	err := p.graphql(ctx, token, `query { organization { id name urlKey logoUrl } }`, nil, &data)
	return &data.Organization, err
}

type label struct {
	Name  string `json:"name"`
	Color string `json:"color"`
}

type labels struct {
	Nodes []label `json:"nodes"`
}

func (l labels) present() []map[string]any {
	out := make([]map[string]any, len(l.Nodes))
	for i, n := range l.Nodes {
		out[i] = map[string]any{"name": n.Name, "color": n.Color}
	}
	return out
}

type person struct {
	Name      string  `json:"name"`
	AvatarURL *string `json:"avatarUrl"`
}

type state struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

var issueQuery = fmt.Sprintf(`query Issue($id: String!) {
  issue(id: $id) {
    identifier title description url createdAt
    creator { name avatarUrl }
    botActor { name userDisplayName }
    state { type name color }
    labels(first: %d) { nodes { name color } }
    team { id }
  }
}`, pageSize)

// unfurlIssue is Linear.unfurlIssue.
func (p *Plugin) unfurlIssue(ctx context.Context, token, id string, actor *policy.Actor) (links.Unfurl, error) {
	var data struct {
		Issue *struct {
			Identifier  string  `json:"identifier"`
			Title       string  `json:"title"`
			Description *string `json:"description"`
			URL         string  `json:"url"`
			CreatedAt   string  `json:"createdAt"`
			Creator     *person `json:"creator"`
			BotActor    *struct {
				Name            *string `json:"name"`
				UserDisplayName *string `json:"userDisplayName"`
			} `json:"botActor"`
			State  *state  `json:"state"`
			Labels *labels `json:"labels"`
			Team   *struct {
				ID string `json:"id"`
			} `json:"team"`
		} `json:"issue"`
	}
	if err := p.graphql(ctx, token, issueQuery, map[string]any{"id": id}, &data); err != nil {
		return nil, err
	}
	issue := data.Issue
	if issue == nil {
		return nil, errors.New("Resource not found")
	}
	if issue.State == nil || issue.Labels == nil {
		return nil, errors.New("Failed to fetch auxiliary data from Linear")
	}

	author := map[string]any{"name": nil, "avatarUrl": ""}
	switch {
	case issue.Creator != nil:
		author["name"] = issue.Creator.Name
		if issue.Creator.AvatarURL != nil {
			author["avatarUrl"] = *issue.Creator.AvatarURL
		}
	case issue.BotActor != nil && issue.BotActor.UserDisplayName != nil:
		author["name"] = *issue.BotActor.UserDisplayName
	case issue.BotActor != nil && issue.BotActor.Name != nil:
		author["name"] = *issue.BotActor.Name
	}
	if author["name"] == nil {
		author["name"] = p.cfg.Translator.T(actor.User, "Unknown")
	}

	teamID := ""
	if issue.Team != nil {
		teamID = issue.Team.ID
	}
	return links.Unfurl{
		"type":        present.UnfurlTypeIssue,
		"url":         issue.URL,
		"id":          issue.Identifier,
		"title":       issue.Title,
		"description": issue.Description,
		"author":      author,
		"labels":      issue.Labels.present(),
		"state": map[string]any{
			"type": issue.State.Type, "name": issue.State.Name, "color": issue.State.Color,
			"completionPercentage": p.completionPercentage(ctx, token, teamID, issue.State),
		},
		"createdAt": issue.CreatedAt,
	}, nil
}

type workflowState struct {
	Name     string  `json:"name"`
	Position float64 `json:"position"`
}

var statesQuery = fmt.Sprintf(`query States($team: ID!) {
  workflowStates(first: %d, filter: { team: { id: { eq: $team } }, type: { eq: "started" } }) { nodes { name position } }
}`, pageSize)

// completionPercentage is Linear.completionPercentage: how far a started
// issue is, from its state's place among the team's started states, with
// done coming after them. It is a half for any other issue, or when that
// cannot be told.
func (p *Plugin) completionPercentage(ctx context.Context, token, teamID string, s *state) float64 {
	const fallback = 0.5
	if s.Type != "started" || teamID == "" {
		return fallback
	}
	var data struct {
		WorkflowStates struct {
			Nodes []workflowState `json:"nodes"`
		} `json:"workflowStates"`
	}
	if err := p.graphql(ctx, token, statesQuery, map[string]any{"team": teamID}, &data); err != nil {
		return fallback
	}
	states := data.WorkflowStates.Nodes
	slices.SortStableFunc(states, func(a, b workflowState) int { return cmp.Compare(a.Position, b.Position) })
	idx := slices.IndexFunc(states, func(st workflowState) bool { return st.Name == s.Name })
	switch {
	case idx == -1, len(states) == 1:
		return fallback
	case len(states) == 2:
		if idx == 0 {
			return 0.5
		}
		return 0.75
	}
	return float64(idx+1) / float64(len(states)+1)
}

var projectQuery = fmt.Sprintf(`query Project($id: String!) {
  project(id: $id) {
    id name color description url progress createdAt targetDate
    lead { name avatarUrl }
    status { type name color }
    labels(first: %d) { nodes { name color } }
  }
}`, pageSize)

// unfurlProject is Linear.unfurlProject.
func (p *Plugin) unfurlProject(ctx context.Context, token, id string) (links.Unfurl, error) {
	var data struct {
		Project *struct {
			ID          string  `json:"id"`
			Name        string  `json:"name"`
			Color       *string `json:"color"`
			Description *string `json:"description"`
			URL         string  `json:"url"`
			Progress    float64 `json:"progress"`
			CreatedAt   string  `json:"createdAt"`
			TargetDate  *string `json:"targetDate"`
			Lead        *person `json:"lead"`
			Status      *state  `json:"status"`
			Labels      *labels `json:"labels"`
		} `json:"project"`
	}
	if err := p.graphql(ctx, token, projectQuery, map[string]any{"id": id}, &data); err != nil {
		return nil, err
	}
	project := data.Project
	if project == nil {
		return nil, errors.New("Resource not found")
	}
	if project.Status == nil || project.Labels == nil {
		return nil, errors.New("Failed to fetch auxiliary data from Linear")
	}
	color := project.Status.Color
	if project.Color != nil {
		color = *project.Color
	}
	var lead any
	if project.Lead != nil {
		avatar := ""
		if project.Lead.AvatarURL != nil {
			avatar = *project.Lead.AvatarURL
		}
		lead = map[string]any{"name": project.Lead.Name, "avatarUrl": avatar}
	}
	return links.Unfurl{
		"type":        present.UnfurlTypeProject,
		"url":         project.URL,
		"id":          project.ID,
		"name":        project.Name,
		"color":       color,
		"description": project.Description,
		"lead":        lead,
		"state":       map[string]any{"type": project.Status.Type, "name": project.Status.Name, "color": project.Status.Color},
		"labels":      project.Labels.present(),
		"progress":    project.Progress,
		"createdAt":   project.CreatedAt,
		"targetDate":  project.TargetDate,
	}, nil
}
