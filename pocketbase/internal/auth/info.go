package auth

import (
	"net/http"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// info is auth.info (server/routes/api/auth/auth.ts): the signed-in user
// with details, their workspace with its allowed domains, the groups they
// belong to, the workspaces they can switch to, and the policies on all of
// them. The collaboration token is only issued to the web app's session.
//
// The sessions cookie that remembers other signed-in workspaces is not
// ported (it is only set when cloud hosted), so a workspace counts as signed
// in when it is the user's own. ValidateSSOAccessTask is not ported either.
func (h *handlers) info(e *core.RequestEvent) error {
	user, team := CurrentUser(e)
	domains, err := AllowedDomains(e.App, team.Id)
	if err != nil {
		return err
	}
	groupRecs, groupUsers, err := userGroups(e.App, user)
	if err != nil {
		return err
	}
	groups, err := present.Groups(e.App, groupRecs)
	if err != nil {
		return err
	}
	presentedGroupUsers := make([]any, len(groupUsers))
	for i, gu := range groupUsers {
		presentedGroupUsers[i] = present.GroupUser(gu, user, nil)
	}
	teams, err := availableTeams(e.App, user)
	if err != nil {
		return err
	}
	presentedTeams := make([]any, len(teams))
	for i, t := range teams {
		presentedTeams[i] = present.AvailableTeam(t, h.teamBaseURL(e, t), t.Id == team.Id)
	}

	data := map[string]any{
		"user": present.UserWith(user, present.UserOptions{IncludeDetails: true, DefaultLanguage: h.cfg.DefaultLanguage}),
		"team": present.Team(team, present.TeamInfo{
			URL:                h.teamBaseURL(e, team),
			EmailSigninEnabled: emailSigninEnabled(e.App, team),
			AllowedDomains:     domains,
		}),
		"groups":         groups,
		"groupUsers":     presentedGroupUsers,
		"availableTeams": presentedTeams,
	}
	if CurrentAuthType(e) == AuthTypeApp {
		token, err := NewCollaborationToken(e.Auth, team.Id)
		if err != nil {
			return err
		}
		data["collaborationToken"] = token
	}

	actor := policy.NewActor(user, team)
	loaded, err := policy.LoadGroups(e.App, actor, groupRecs)
	if err != nil {
		return err
	}
	policies := []policy.Policy{policy.TeamPolicy(actor, h.cfg.CloudHosted)}
	policies = append(policies, policy.UserPolicies(actor, []*core.Record{user})...)
	policies = append(policies, policy.GroupPolicies(actor, loaded)...)
	return e.JSON(http.StatusOK, map[string]any{"data": data, "policies": policies})
}

// userGroups is User.groups: the groups of the user's workspace they belong
// to, with their membership of each, oldest group first.
func userGroups(app core.App, user *core.Record) ([]*core.Record, []*core.Record, error) {
	var memberships []*core.Record
	err := app.RecordQuery("group_users").
		InnerJoin("groups g", dbx.NewExp("g.id = group_users.groupId")).
		Where(dbx.HashExp{"group_users.userId": user.Id, "g.teamId": user.GetString("teamId"), "g.deletedAt": ""}).
		OrderBy("g.createdAt ASC", "g.id ASC").
		All(&memberships)
	if err != nil || len(memberships) == 0 {
		return nil, memberships, err
	}
	ids := make([]string, len(memberships))
	for i, m := range memberships {
		ids[i] = m.GetString("groupId")
	}
	groups, err := app.FindRecordsByIds("groups", ids)
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[string]*core.Record, len(groups))
	for _, g := range groups {
		byID[g.Id] = g
	}
	ordered := make([]*core.Record, len(ids))
	for i, id := range ids {
		ordered[i] = byID[id]
	}
	return ordered, memberships, nil
}

// availableTeams is User.availableTeams: the workspaces where a user with
// the same email exists, oldest first. A user without an email only has
// their own workspace.
func availableTeams(app core.App, user *core.Record) ([]*core.Record, error) {
	email := user.GetString("email")
	if email == "" {
		team, err := app.FindRecordById("teams", user.GetString("teamId"))
		if err != nil {
			return nil, err
		}
		return []*core.Record{team}, nil
	}
	var teams []*core.Record
	err := app.RecordQuery("teams").Distinct(true).
		InnerJoin("users u", dbx.NewExp("u.teamId = teams.id AND u.deletedAt = ''")).
		Where(dbx.HashExp{"u.email": email, "teams.deletedAt": ""}).
		OrderBy("teams.createdAt ASC", "teams.id ASC").
		All(&teams)
	return teams, err
}
