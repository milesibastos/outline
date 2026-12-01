package auth

import (
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"
)

// OptionalUser is RequireUser for routes that also serve anonymous requests,
// such as signed file downloads: it loads the session's user and workspace
// for CurrentUser when there is a valid session, and otherwise lets the
// request through with CurrentUser returning nil.
func OptionalUser(cfg Config) *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineOptionalUser",
		Func: func(e *core.RequestEvent) error {
			if user, team, account, err := sessionUser(e, cfg); err == nil {
				e.Auth = account
				e.Set(userKey, user)
				e.Set(teamKey, team)
			}
			return e.Next()
		},
	}
}
