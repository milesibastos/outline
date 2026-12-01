package auth

import (
	"errors"
	"net/http"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"
)

// OptionalUser is RequireUser for routes that also serve anonymous requests,
// such as signed file downloads: it loads the session's user and workspace
// for CurrentUser when there is a valid session, and otherwise lets the
// request through with CurrentUser returning nil. Errors other than a missing
// or rejected session, such as a failing database, are returned rather than
// treating a signed-in request as anonymous.
func OptionalUser(cfg Config) *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineOptionalUser",
		Func: func(e *core.RequestEvent) error {
			s, err := sessionUser(e, cfg)
			if err != nil {
				var authErr *Error
				if !errors.As(err, &authErr) {
					return err
				}

				// Valid credentials that do not reach the route are
				// refused rather than treated as anonymous.
				if authErr.Status == http.StatusForbidden && authErr.ID == "authorization_error" {
					return apiError(e, authErr)
				}
				return e.Next()
			}
			s.set(e)
			return e.Next()
		},
	}
}
