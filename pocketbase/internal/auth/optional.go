package auth

import (
	"errors"
	"net/http"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
)

// OptionalUser is RequireUser for routes that also serve anonymous requests,
// such as signed file downloads: it loads the session's user and workspace
// for CurrentUser when there is a valid session, and otherwise lets the
// request through with CurrentUser returning nil. As in the Node server,
// credentials that are valid but do not reach the route, such as a suspended
// user or an API key without the route in its scope, are refused rather than
// treated as anonymous. Errors other than a missing or rejected session, such
// as a failing database, are returned too.
func OptionalUser(cfg Config) *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineOptionalUser",
		Func: func(e *core.RequestEvent) error {
			s, err := sessionUser(e, cfg)
			if err == nil {
				err = s.authorize(e)
			}
			if err != nil {
				var authErr *Error
				if !errors.As(err, &authErr) {
					return err
				}
				if authErr.Status == http.StatusForbidden {
					return apiError(e, authErr)
				}
				return e.Next()
			}
			s.set(e)
			return e.Next()
		},
	}
}

// OptionalUserUnless is OptionalUser for routes where some requests are
// authorized by other means, such as a signature: when skip returns true,
// the request's credentials are ignored and it goes through as anonymous,
// like the skip option of the Node server's auth middleware. It has
// OptionalUser's id, so bound to a route it takes the place of an
// OptionalUser bound to the route's group.
//
// @param cfg the deployment settings sessions are read with.
// @param skip reports whether the request's credentials are to be ignored.
// @return the middleware.
func OptionalUserUnless(cfg Config, skip func(e *core.RequestEvent) bool) *hook.Handler[*core.RequestEvent] {
	h := OptionalUser(cfg)
	load := h.Func
	h.Func = func(e *core.RequestEvent) error {
		if skip(e) {
			return e.Next()
		}
		return load(e)
	}
	return h
}
