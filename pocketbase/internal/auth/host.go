package auth

import "github.com/pocketbase/pocketbase/core"

// TeamIDForRequest is getTeamFromContext(ctx, { includeOAuthState: false })?.id:
// the workspace a request is for, by its host when cloud hosted and the
// newest workspace otherwise, or "" when there is none.
func TeamIDForRequest(e *core.RequestEvent, cfg Config) (string, error) {
	team, err := teamForHost(e.App, cfg, requestHost(e))
	if err != nil || team == nil {
		return "", err
	}
	return team.Id, nil
}
