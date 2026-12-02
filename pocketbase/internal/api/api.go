// Package api holds what every ported Outline RPC endpoint (/api/<model>.<action>)
// shares: Outline's error ids and its response envelope.
package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"
	"github.com/pocketbase/pocketbase/tools/router"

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

func AuthenticationError(msg string) error {
	return &Error{http.StatusUnauthorized, "authentication_required", msg}
}

func AuthorizationError() error {
	return &Error{http.StatusForbidden, "authorization_error", "Authorization error"}
}

func NotFoundError() error {
	return &Error{http.StatusNotFound, "not_found", "Resource not found"}
}

// Errorer is an error that carries its own Outline API error, such as a
// sign-in failure from the auth package.
type Errorer interface {
	APIError() *Error
}

// Envelope returns a middleware that writes errors returned by the route, or
// by middlewares that run after it (such as apis.BodyLimit), in Outline's
// format: {ok: false, error, status, message}. Bind it to the route group of
// the ported endpoints.
func Envelope() *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineApiEnvelope",
		// Inside PocketBase's request logger, so the log records the status
		// written here, and before any other route middleware.
		Priority: apis.DefaultActivityLoggerMiddlewarePriority + 1,
		Func: func(e *core.RequestEvent) error {
			err := e.Next()
			if err == nil || e.Written() {
				return err
			}
			ae := toError(e, err)
			if jsonErr := e.JSON(ae.Status, map[string]any{
				"ok": false, "error": ae.ID, "status": ae.Status, "message": ae.Message,
			}); jsonErr != nil {
				return jsonErr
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

// Pagination is the offset and limit of a list route, as the pagination
// middleware in the Node server. Embed it in the route's body.
type Pagination struct {
	Offset int `json:"offset"`
	Limit  int `json:"limit"`
}

// Check reads limit and offset from the query string, where nextPath
// carries them and where they win over the body as in the Node server,
// fills in the default limit and refuses values out of range.
//
// @param e the request.
// @return an InvalidRequestError when a value is not a number or out of range.
func (p *Pagination) Check(e *core.RequestEvent) error {
	params := []struct {
		name string
		dst  *int
	}{{"limit", &p.Limit}, {"offset", &p.Offset}}
	for _, param := range params {
		raw := e.Request.URL.Query().Get(param.name)
		if raw == "" {
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil {
			return InvalidRequestError(fmt.Sprintf("Pagination %s must be a valid number", param.name))
		}
		*param.dst = n
	}
	if p.Limit == 0 {
		p.Limit = 25
	}
	if p.Limit < 0 || p.Limit > 100 {
		return InvalidRequestError("Pagination limit must be between 1 and 100")
	}
	if p.Offset < 0 {
		return InvalidRequestError("Pagination offset must be greater than or equal to 0")
	}
	return nil
}

// Response is the pagination field of a list answer, with the path of the
// next page.
//
// @param path the path of the list route.
// @return the offset, limit and nextPath of the answer.
func (p Pagination) Response(path string) map[string]any {
	return map[string]any{
		"offset":   p.Offset,
		"limit":    p.Limit,
		"nextPath": fmt.Sprintf("%s?limit=%d&offset=%d", path, p.Limit, p.Offset+p.Limit),
	}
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

// toError converts any error returned by a route into an Outline API error.
func toError(e *core.RequestEvent, err error) *Error {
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
	default:
		e.App.Logger().Error("Outline API error", "path", e.Request.URL.Path, "error", err)
		return &Error{http.StatusInternalServerError, "internal_server_error", "Internal error"}
	}
}
