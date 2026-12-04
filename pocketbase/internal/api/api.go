// Package api holds what every ported Outline RPC endpoint (/api/<model>.<action>)
// shares: Outline's error ids and its response envelope.
package api

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strings"

	validation "ganigeorgiev.com/pocketbase/ozzo-validation/v4"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"

	"github.com/milesibastos/outline/pocketbase/internal/repo"
)

// Error is an error with Outline's API error id, as in server/errors.ts.
type Error struct {
	Status  int
	ID      string
	Message string
}

func (e *Error) Error() string { return e.Message }

func ValidationError(format string, args ...any) error {
	return &Error{http.StatusBadRequest, "validation_error", fmt.Sprintf(format, args...)}
}

func InvalidRequestError(msg string) error {
	return &Error{http.StatusBadRequest, "invalid_request", msg}
}

// ParamRequiredError is a required parameter that is missing, which a
// handler checks itself rather than its schema.
func ParamRequiredError(msg string) error {
	return &Error{http.StatusBadRequest, "param_required", msg}
}

func AuthenticationError(msg string) error {
	return &Error{http.StatusUnauthorized, "authentication_required", msg}
}

func AuthorizationError() error {
	return &Error{http.StatusForbidden, "authorization_error", "Authorization error"}
}

// RoleRequiredError is the authorization error of a route that needs a
// higher role ("Member role required").
func RoleRequiredError(role string) error {
	return &Error{http.StatusForbidden, "authorization_error", strings.ToUpper(role[:1]) + role[1:] + " role required"}
}

// DocumentConflictError is a document update that lost a race with another
// change to the document.
func DocumentConflictError(msg string) error {
	if msg == "" {
		msg = "Document has been modified since the provided revision"
	}
	return &Error{http.StatusConflict, "document_conflict", msg}
}

// PaymentRequiredError is the error of a resource that needs a paid plan,
// such as a document imported during a trial.
func PaymentRequiredError() error {
	return &Error{http.StatusPaymentRequired, "payment_required", "Payment required"}
}

// IncorrectEditionError is functionality that Outline's community edition
// does not have.
func IncorrectEditionError(msg string) error {
	return &Error{http.StatusPaymentRequired, "incorrect_edition", msg}
}

// NotFoundError is a missing resource, with an optional message.
func NotFoundError(msg ...string) error {
	if len(msg) > 0 {
		return &Error{http.StatusNotFound, "not_found", msg[0]}
	}
	return &Error{http.StatusNotFound, "not_found", "Resource not found"}
}

// UnprocessableEntityError is a request that is valid but cannot be done
// now, such as a second import while one is running.
func UnprocessableEntityError(msg string) error {
	return &Error{http.StatusUnprocessableEntity, "unprocessable_entity", msg}
}

// Errorer is an error that carries its own Outline API error, such as a
// sign-in failure from the auth package.
type Errorer interface {
	APIError() *Error
}

// EnvelopePriority runs an error envelope inside PocketBase's request
// logger, so the log records the status written there, and before any other
// route middleware.
const EnvelopePriority = apis.DefaultActivityLoggerMiddlewarePriority + 1

// Envelope returns a middleware that writes errors returned by the route, or
// by middlewares that run after it (such as apis.BodyLimit), in Outline's
// format: {ok: false, error, status, message}, or as Outline's error page
// for a request that prefers HTML, such as a browser following a link.
// Bind it to the route group of the ported endpoints.
func Envelope() *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id:       "outlineApiEnvelope",
		Priority: EnvelopePriority,
		Func: func(e *core.RequestEvent) error {
			err := e.Next()
			if err == nil || e.Written() {
				return err
			}
			ae := ToError(e, err)

			// RFC 6750 §3: a 401 carries a challenge for the Bearer scheme,
			// unless the route set its own.
			if ae.Status == http.StatusUnauthorized && e.Response.Header().Get("WWW-Authenticate") == "" {
				e.Response.Header().Set("WWW-Authenticate", "Bearer")
			}
			var writeErr error
			if prefersHTML(e.Request.Header.Get("Accept")) {
				writeErr = e.HTML(ae.Status, errorHTML(ae))
			} else {
				writeErr = e.JSON(ae.Status, map[string]any{
					"ok": false, "error": ae.ID, "status": ae.Status, "message": ae.Message,
				})
			}
			if writeErr != nil {
				return writeErr
			}
			// Hand the error on to the request logger. The response is
			// already written, so PocketBase's error handler leaves it alone.
			return err
		},
	}
}

// OK writes a successful response with Outline's "status" and "ok" fields
// added to body.
func OK(e *core.RequestEvent, body map[string]any) error {
	body["status"] = http.StatusOK
	body["ok"] = true
	return e.JSON(http.StatusOK, body)
}

// statusIDs maps PocketBase error statuses to Outline error ids.
var statusIDs = map[int]string{
	http.StatusBadRequest:            "validation_error",
	http.StatusUnauthorized:          "authentication_required",
	http.StatusForbidden:             "authorization_error",
	http.StatusNotFound:              "not_found",
	http.StatusRequestEntityTooLarge: "payload_too_large",
	http.StatusTooManyRequests:       "rate_limit_exceeded",
}

// ToError converts any error returned by a route into an Outline API error.
func ToError(e *core.RequestEvent, err error) *Error {
	if ae := KnownError(err); ae != nil {
		return ae
	}
	if ae := transformedError(err); ae != nil {
		return ae
	}
	e.App.Logger().Error("Outline API error", "path", e.Request.URL.Path, "error", err)
	return &Error{http.StatusInternalServerError, "internal_server_error", "Internal error"}
}

// transformedError is the API error that apiErrorHandler answers a plain
// error with: a missing row or file, or an error that says so, is a 404, and
// an error that says it is an authorization error is one. It applies to API
// responses only, so KnownError, which also gives the message of an MCP
// tool's error, leaves these errors alone.
func transformedError(err error) *Error {
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, fs.ErrNotExist) {
		return NotFoundError().(*Error)
	}
	switch msg := strings.ToLower(err.Error()); {
	case strings.Contains(msg, "not found"):
		return NotFoundError().(*Error)
	case strings.Contains(msg, "authorization error"):
		return AuthorizationError().(*Error)
	}
	return nil
}

// KnownError is the Outline API error of an error the API knows how to
// report, or nil for an unexpected one.
func KnownError(err error) *Error {
	var ae *Error
	var errorer Errorer
	var re *router.ApiError
	var ve validation.Errors
	switch {
	case errors.As(err, &ae):
		return ae
	case errors.As(err, &errorer):
		return errorer.APIError()
	case errors.Is(err, repo.ErrNotFound):
		return NotFoundError().(*Error)
	case errors.Is(err, repo.ErrForbidden):
		return AuthorizationError().(*Error)
	case errors.As(err, &ve):
		// Record validation failures from app.Save are the request's fault.
		return &Error{http.StatusBadRequest, "validation_error", ve.Error()}
	case errors.As(err, &re):
		id, ok := statusIDs[re.Status]
		if !ok {
			id = "internal_server_error"
		}
		return &Error{re.Status, id, re.Message}
	}
	return nil
}

// AllowOutlineTokens removes the check PocketBase added in v0.42.0 that
// answers 401 to any Authorization header it cannot resolve to one of its
// own auth records. Outline's API keys, OAuth access tokens, the sidecar's
// secret and OAuth client credentials ride on that header, and Outline's
// middleware checks them instead, as before v0.42.0.
func AllowOutlineTokens(r *router.Router[*core.RequestEvent]) {
	r.Unbind(apis.DefaultRejectUnknownTokenMiddlewareId)
}
