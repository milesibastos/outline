package gitlab

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
)

// webhookTeamsKey keeps the teams whose self-hosted instance signed a
// system hook (ctx.state.webhookTeamIds).
const webhookTeamsKey = "gitlabWebhookTeamIds"

// webhookSecret is the secret a system hook is checked with: the OAuth app
// secret of gitlab.com, or for another instance, named by its
// X-Gitlab-Instance header, the client secret of a team's integration with
// it that matches the hook's token. The hook then applies to those teams
// only.
func (p *Plugin) webhookSecret(e *core.RequestEvent) (string, error) {
	instance := strings.TrimRight(e.Request.Header.Get("X-Gitlab-Instance"), "/")
	if instance == "" || instance == defaultURL {
		return p.cfg.ClientSecret, nil
	}
	var list []*core.Record
	err := e.App.RecordQuery(integrations.Collection).
		AndWhere(dbx.HashExp{"service": Service, "deletedAt": ""}).
		AndWhere(dbx.NewExp("json_extract([[settings]], '$.gitlab.url') = {:url}", dbx.Params{"url": instance})).
		All(&list)
	if err != nil {
		return "", err
	}
	token := e.Request.Header.Get("X-Gitlab-Token")
	var (
		secret  string
		teamIDs []string
	)
	for _, rec := range list {
		authn, err := p.authentication(e.App, rec)
		if err != nil {
			return "", err
		}
		if authn == nil || authn.ClientSecret == "" || subtle.ConstantTimeCompare([]byte(authn.ClientSecret), []byte(token)) != 1 {
			continue
		}
		secret = authn.ClientSecret
		if teamID := rec.GetString("teamId"); !slices.Contains(teamIDs, teamID) {
			teamIDs = append(teamIDs, teamID)
		}
	}
	e.Set(webhookTeamsKey, teamIDs)
	return secret, nil
}

// webhookProps are the props of GitLabWebhookTask: the hook's id, its
// payload, and the team it applies to, or every team when empty.
type webhookProps struct {
	HookID  string          `json:"hookId"`
	Payload json.RawMessage `json:"payload"`
	TeamID  string          `json:"teamId"`
}

// receiveWebhook is gitlab.webhooks: a system hook is handled by
// GitLabWebhookTask, once for each team it applies to.
func (p *Plugin) receiveWebhook(e *core.RequestEvent) error {
	raw, err := integrations.WebhookBody(e)
	if err != nil {
		return api.InvalidRequestError("could not read the request body")
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil {
		return api.InvalidRequestError("request body must be a JSON object")
	}
	teamIDs, _ := e.Get(webhookTeamsKey).([]string)
	if len(teamIDs) == 0 {
		teamIDs = []string{""}
	}
	for _, teamID := range teamIDs {
		err := p.webhook.Schedule(e.App, webhookProps{HookID: e.Request.Header.Get("X-Gitlab-Webhook-UUID"), Payload: raw, TeamID: teamID})
		if err != nil {
			return err
		}
	}
	return e.NoContent(http.StatusAccepted)
}

// webhookPayload is the part of system hooks the task reads. Ids may come
// as numbers or strings.
type webhookPayload struct {
	EventName          string `json:"event_name"`
	OldFullPath        string `json:"old_full_path"`
	OldUsername        string `json:"old_username"`
	FullPath           string `json:"full_path"`
	Username           string `json:"username"`
	GroupID            any    `json:"group_id"`
	UserID             any    `json:"user_id"`
	ProjectID          any    `json:"project_id"`
	ProjectNamespaceID any    `json:"project_namespace_id"`
	Name               string `json:"name"`
	PathWithNamespace  string `json:"path_with_namespace"`
	Changes            []struct {
		Before string `json:"before"`
	} `json:"changes"`
	Project *struct {
		Name              string `json:"name"`
		PathWithNamespace string `json:"path_with_namespace"`
	} `json:"project"`
}

// id formats an id of a payload, or is empty when there is none.
func id(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

// handleWebhook is GitLabIssueProvider.handleWebhook: it keeps the issue
// sources of the integrations up to date with renamed, moved, created and
// deleted projects and namespaces.
func (p *Plugin) handleWebhook(ctx context.Context, app core.App, props webhookProps) error {
	var payload webhookPayload
	if err := json.Unmarshal(props.Payload, &payload); err != nil {
		return err
	}
	switch payload.EventName {
	case "":
		app.Logger().Warn("Received GitLab webhook without event name", "hookId", props.HookID)
		return nil
	case "project_update", "project_transfer", "project_rename":
		return updateProject(app, props.TeamID, payload)
	case "repository_update":
		return createProject(app, props.TeamID, payload)
	case "project_destroy":
		return destroyProject(app, props.TeamID, payload)
	case "group_rename", "user_rename":
		return updateNamespace(app, props.TeamID, payload)
	case "user_destroy", "group_destroy":
		return destroyNamespace(app, props.TeamID, payload)
	}
	return nil
}

// find is the GitLab integrations of the team, or of every team when it is
// empty, that match where.
func find(app core.App, teamID string, where dbx.Expression) ([]*core.Record, error) {
	q := app.RecordQuery(integrations.Collection).
		AndWhere(dbx.HashExp{"service": Service, "deletedAt": ""}).
		AndWhere(where)
	if teamID != "" {
		q.AndWhere(dbx.HashExp{"teamId": teamID})
	}
	var list []*core.Record
	return list, q.All(&list)
}

// hasSource matches integrations with an issue source whose field at path
// (such as "$.id") has the value.
func hasSource(path, value string) dbx.Expression {
	return dbx.NewExp("EXISTS (SELECT 1 FROM json_each(COALESCE(NULLIF([[issueSources]], ''), '[]')) WHERE json_extract(value, '"+path+"') = {:source})", dbx.Params{"source": value})
}

// ofAccount matches integrations that connect the GitLab account.
func ofAccount(userID string) dbx.Expression {
	n, _ := strconv.ParseInt(userID, 10, 64)
	return dbx.NewExp("json_extract([[settings]], '$.gitlab.installation.account.id') = {:account}", dbx.Params{"account": n})
}

// parentPath is the namespace of a project's full path.
func parentPath(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[:i]
	}
	return ""
}

// updateNamespace renames the owner of the sources of a renamed group or
// user, in the first integration that has one.
func updateNamespace(app core.App, teamID string, payload webhookPayload) error {
	name := payload.OldFullPath
	if name == "" {
		name = payload.OldUsername
	}
	list, err := find(app, teamID, hasSource("$.owner.name", name))
	if err != nil {
		return err
	}
	if len(list) == 0 {
		app.Logger().Warn("GitLab namespace_update event without integration")
		return nil
	}
	newName := payload.FullPath
	if newName == "" {
		newName = payload.Username
	}
	if newName == "" {
		app.Logger().Warn("GitLab namespace_update event without new name")
		return nil
	}
	return integrations.UpdateIssueSources(app, list[0].Id, func(sources []integrations.IssueSource) []integrations.IssueSource {
		out := slices.Clone(sources)
		for i, s := range out {
			if s.Owner.Name == name {
				if groupID := id(payload.GroupID); groupID != "" {
					out[i].Owner.ID = groupID
				}
				out[i].Owner.Name = newName
			}
		}
		return out
	})
}

// destroyNamespace drops the sources of a deleted group from the
// integrations, or deletes the integrations of a deleted user.
func destroyNamespace(app core.App, teamID string, payload webhookPayload) error {
	userID := id(payload.UserID)
	var where dbx.Expression
	switch {
	case userID != "":
		where = ofAccount(userID)
	case payload.FullPath != "":
		where = hasSource("$.owner.name", payload.FullPath)
	default:
		app.Logger().Warn("GitLab namespace_destroy event without user_id or full_path")
		return nil
	}
	list, err := find(app, teamID, where)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		app.Logger().Warn("GitLab namespace_destroy event without integration")
		return nil
	}
	for _, rec := range list {
		if payload.FullPath != "" {
			err = integrations.UpdateIssueSources(app, rec.Id, func(sources []integrations.IssueSource) []integrations.IssueSource {
				return slices.DeleteFunc(slices.Clone(sources), func(s integrations.IssueSource) bool { return s.Owner.Name == payload.FullPath })
			})
		} else {
			rec.Set("deletedAt", types.NowDateTime())
			err = app.Save(rec)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// destroyProject drops a deleted project from the integrations' sources.
func destroyProject(app core.App, teamID string, payload webhookPayload) error {
	projectID := id(payload.ProjectID)
	list, err := find(app, teamID, hasSource("$.id", projectID))
	if err != nil {
		return err
	}
	if len(list) == 0 {
		app.Logger().Warn("GitLab project_destroy event without integration")
		return nil
	}
	for _, rec := range list {
		err := integrations.UpdateIssueSources(app, rec.Id, func(sources []integrations.IssueSource) []integrations.IssueSource {
			return slices.DeleteFunc(slices.Clone(sources), func(s integrations.IssueSource) bool { return s.ID == projectID })
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// newBranch is the commit a push that creates a repository starts from.
var newBranch = regexp.MustCompile(`^0{40}$`)

// createProject adds a project created by a user to the sources of the
// first integration that connects them: a repository_update whose changes
// start from no commit.
func createProject(app core.App, teamID string, payload webhookPayload) error {
	created := slices.ContainsFunc(payload.Changes, func(c struct {
		Before string `json:"before"`
	}) bool {
		return newBranch.MatchString(c.Before)
	})
	projectID := id(payload.ProjectID)
	if !created || payload.Project == nil || projectID == "" {
		return nil
	}
	list, err := find(app, teamID, ofAccount(id(payload.UserID)))
	if err != nil {
		return err
	}
	if len(list) == 0 {
		app.Logger().Warn("GitLab project_create event without integration")
		return nil
	}
	source := integrations.IssueSource{
		ID:   projectID,
		Name: payload.Project.Name,
		// The payload does not have the namespace's id.
		Owner:   integrations.Owner{Name: parentPath(payload.Project.PathWithNamespace)},
		Service: Service,
	}
	return integrations.UpdateIssueSources(app, list[0].Id, func(sources []integrations.IssueSource) []integrations.IssueSource {
		return append(slices.Clone(sources), source)
	})
}

// updateProject renames or moves a project in the integrations' sources.
func updateProject(app core.App, teamID string, payload webhookPayload) error {
	if payload.Name == "" || payload.PathWithNamespace == "" {
		return nil
	}
	projectID := id(payload.ProjectID)
	list, err := find(app, teamID, hasSource("$.id", projectID))
	if err != nil {
		return err
	}
	if len(list) == 0 {
		app.Logger().Warn("GitLab project_update event without integration")
		return nil
	}
	for _, rec := range list {
		err := integrations.UpdateIssueSources(app, rec.Id, func(sources []integrations.IssueSource) []integrations.IssueSource {
			out := slices.Clone(sources)
			if i := slices.IndexFunc(out, func(s integrations.IssueSource) bool { return s.ID == projectID }); i >= 0 {
				out[i].Name = payload.Name
				out[i].Owner = integrations.Owner{ID: id(payload.ProjectNamespaceID), Name: parentPath(payload.PathWithNamespace)}
			}
			return out
		})
		if err != nil {
			return err
		}
	}
	return nil
}
