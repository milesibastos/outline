package auth

import (
	"slices"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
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
// in when it is the user's own.
func (h *handlers) info(e *core.RequestEvent) error {
	user, team := CurrentUser(e)

	// Unless the user just signed in, check that they still have access at
	// the providers they sign in with. Passkey sessions are included.
	signedInAt := user.GetDateTime("lastSignedInAt")
	if !slices.Contains(nonSSOServices, currentService(e)) && !signedInAt.IsZero() &&
		time.Since(signedInAt.Time()) > ssoRevalidateAfter {
		h.scheduleSSOValidation(e.App, user.Id)
	}

	domains, err := AllowedDomains(e.App, team.Id)
	if err != nil {
		return err
	}
	memberships, groupRecs, err := userGroups(e.App, user)
	if err != nil {
		return err
	}
	teams, err := availableTeams(e.App, user)
	if err != nil {
		return err
	}
	actor := policy.NewActor(user, team)
	loaded, err := policy.LoadGroups(e.App, actor, groupRecs)
	if err != nil {
		return err
	}
	groups, err := present.Groups(e.App, groupRecs)
	if err != nil {
		return err
	}

	groupUsers := make([]any, len(memberships))
	for i, gu := range memberships {
		groupUsers[i] = present.GroupUser(gu, user, nil)
	}
	switchable := make([]any, len(teams))
	for i, t := range teams {
		switchable[i] = present.AvailableTeam(t, h.teamBaseURL(e, t), t.Id == team.Id)
	}
	data := map[string]any{
		"user":           present.UserWith(user, present.UserOptions{IncludeDetails: true, DefaultLanguage: h.cfg.DefaultLanguage}),
		"team":           PresentTeam(e, h.cfg, team, domains),
		"groups":         groups,
		"groupUsers":     groupUsers,
		"availableTeams": switchable,
	}
	if CurrentAuthType(e) == AuthTypeApp {
		token, err := NewCollaborationToken(e.Auth, team.Id)
		if err != nil {
			return err
		}
		data["collaborationToken"] = token
	}
	policies := slices.Concat(
		[]policy.Policy{policy.TeamPolicy(actor, h.cfg.CloudHosted)},
		policy.UserPolicies(actor, []*core.Record{user}),
		policy.GroupPolicies(actor, loaded),
	)
	return api.OK(e, map[string]any{"data": data, "policies": policies})
}

// userGroups is User.groups: the user's memberships of the groups of their
// workspace, oldest group first, and those groups.
func userGroups(app core.App, user *core.Record) ([]*core.Record, []*core.Record, error) {
	var memberships []*core.Record
	err := app.RecordQuery("group_users").
		InnerJoin("groups g", dbx.NewExp("g.id = group_users.groupId")).
		Where(dbx.HashExp{"group_users.userId": user.Id, "g.teamId": user.GetString("teamId"), "g.deletedAt": ""}).
		OrderBy("g.createdAt ASC", "g.id ASC").
		All(&memberships)
	if err != nil {
		return nil, nil, err
	}
	ids := make([]string, len(memberships))
	for i, m := range memberships {
		ids[i] = m.GetString("groupId")
	}
	byID, err := present.ByID(app, "groups", ids)
	if err != nil {
		return nil, nil, err
	}

	// A group removed since the first query is left out with its membership,
	// so that no nil group reaches the presenters.
	kept := make([]*core.Record, 0, len(ids))
	groups := make([]*core.Record, 0, len(ids))
	for i, id := range ids {
		g, ok := byID[id]
		if !ok {
			continue
		}
		kept = append(kept, memberships[i])
		groups = append(groups, g)
	}
	return kept, groups, nil
}

// availableTeams is User.availableTeams: the workspaces where a user with
// the same email exists, oldest first. A user without an email only has
// their own workspace.
func availableTeams(app core.App, user *core.Record) ([]*core.Record, error) {
	var teams []*core.Record
	err := app.RecordQuery("teams").
		Where(dbx.NewExp("teams.deletedAt = '' AND (teams.id = {:team} OR ({:email} != '' AND teams.id IN "+
			"(SELECT teamId FROM users WHERE email = {:email} AND deletedAt = '')))",
			dbx.Params{"team": user.GetString("teamId"), "email": user.GetString("email")})).
		OrderBy("teams.createdAt ASC", "teams.id ASC").
		All(&teams)
	return teams, err
}
