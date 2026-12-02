package auth

import "github.com/pocketbase/pocketbase/core"

// TeamForRequest is getTeamFromContext(ctx, { includeOAuthState: false }):
// the workspace a request is for, by its host when cloud hosted and the
// newest workspace otherwise, or nil when there is none.
func TeamForRequest(e *core.RequestEvent, cfg Config) (*core.Record, error) {
	return teamForHost(e.App, cfg, requestHost(e))
}
