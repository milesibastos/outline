package oauth

import (
	"errors"
	"net/http"

	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"
	"github.com/pocketbase/pocketbase/tools/router"

	"github.com/milesibastos/outline/pocketbase/internal/api"
)

// Error is an OAuth 2.0 error (RFC 6749 §5.2), as @node-oauth/oauth2-server
// throws: Code is the error code clients act on, Status the HTTP status.
type Error struct {
	Status      int
	Code        string
	Description string
}

func (e *Error) Error() string { return e.Description }

// The library's error classes.
func errInvalidRequest(msg string) error {
	return &Error{http.StatusBadRequest, "invalid_request", msg}
}

func errInvalidClient(msg string) error {
	return &Error{http.StatusBadRequest, "invalid_client", msg}
}

func errInvalidGrant(msg string) error {
	return &Error{http.StatusBadRequest, "invalid_grant", msg}
}

func errInvalidScope(msg string) error {
	return &Error{http.StatusBadRequest, "invalid_scope", msg}
}

func errUnauthorizedClient(msg string) error {
	return &Error{http.StatusBadRequest, "unauthorized_client", msg}
}

func errUnsupportedGrantType(msg string) error {
	return &Error{http.StatusBadRequest, "unsupported_grant_type", msg}
}

func errUnsupportedResponseType(msg string) error {
	return &Error{http.StatusBadRequest, "unsupported_response_type", msg}
}

func errAccessDenied(msg string) error {
	return &Error{http.StatusBadRequest, "access_denied", msg}
}

// errInvalidRedirectURI is InvalidRedirectUriError in server/errors.ts.
func errInvalidRedirectURI(msg string) error {
	return &api.Error{Status: http.StatusBadRequest, ID: "invalid_redirect_uri", Message: msg}
}

// envelope is oauthErrorHandler: errors from the /oauth routes are answered
// as {error, error_description}, as RFC 6749 asks, instead of the API's
// format. Errors of the OAuth library keep their code; others map from
// their status.
func envelope() *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id:       "outlineOAuthErrors",
		Priority: api.Envelope().Priority,
		Func: func(e *core.RequestEvent) error {
			err := e.Next()
			if err == nil || e.Written() {
				return err
			}
			status, code, description := toOAuthError(e, err)
			if status < http.StatusInternalServerError {
				e.App.Logger().Info("OAuth request rejected", "path", e.Request.URL.Path, "status", status, "error", code, "error_description", description)
			}
			if jsonErr := e.JSON(status, map[string]any{"error": code, "error_description": description}); jsonErr != nil {
				return jsonErr
			}
			return err
		},
	}
}

func toOAuthError(e *core.RequestEvent, err error) (int, string, string) {
	var oe *Error
	if errors.As(err, &oe) {
		if oe.Status >= http.StatusInternalServerError {
			return oe.Status, "server_error", oe.Description
		}
		return oe.Status, oe.Code, oe.Description
	}

	var ae *api.Error
	var errorer api.Errorer
	var re *router.ApiError
	var ve validation.Errors
	switch {
	case errors.As(err, &ae):
	case errors.As(err, &errorer):
		ae = errorer.APIError()
	case errors.As(err, &ve):
		ae = &api.Error{Status: http.StatusBadRequest, ID: "validation_error", Message: ve.Error()}
	case errors.As(err, &re):
		ae = &api.Error{Status: re.Status, Message: re.Message}
	default:
		e.App.Logger().Error("OAuth error", "path", e.Request.URL.Path, "error", err)
		return http.StatusInternalServerError, "server_error", "Internal error"
	}

	code := "server_error"
	switch {
	case ae.ID == "invalid_redirect_uri":
		code = ae.ID
	case ae.Status == http.StatusBadRequest:
		code = "invalid_request"
	case ae.Status == http.StatusUnauthorized || ae.ID == "invalid_client_metadata":
		code = "invalid_client"
	}
	return ae.Status, code, ae.Message
}
