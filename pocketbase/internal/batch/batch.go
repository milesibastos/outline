// Package batch ports server/routes/api/batch: the batch endpoint, which
// runs several allowlisted API calls in one request and answers with each
// call's own response envelope.
//
// Each call is dispatched through the server's own router, as a request to
// /api/<method> with the batch request's headers (so the same session, CSRF
// token and client IP), and so it gets that route's authentication,
// validation, rate limit, error handling and presenters.
//
// Differences from the Node server:
//   - Calls run one at a time, in request order; Node runs two at a time
//     (documents.move alone). SQLite serializes writes anyway.
//   - The request's socket timeout is not raised with the number of calls;
//     the server's write timeout is already five minutes.
//   - PocketBase serves its own record batch API at /api/batch (off unless
//     enabled in its settings). This endpoint takes that path's requests
//     (see service.Bind), so the record batch API is not reachable.
//   - A call that fails unexpectedly reports the error id that route gives
//     outside a batch ("internal_server_error" in the Go server), where Node
//     reports "internal_error".
package batch

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// MaxRequests is BatchMaxRequests, the most calls one batch may hold.
const MaxRequests = 25

// Methods is BatchableApiMethods, the calls a batch may hold: simple JSON
// mutations, with no reads, redirects, file responses or response headers.
var Methods = []string{
	"documents.update",
	"documents.move",
	"documents.archive",
	"documents.restore",
	"documents.unpublish",
	"documents.delete",
	"collections.update",
	"collections.move",
	"collections.archive",
	"collections.restore",
	"collections.delete",
	"stars.create",
	"stars.delete",
	"pins.create",
	"pins.delete",
}

// Register binds the batch endpoint. deps must have its defaults filled
// (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps) {
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		// The calls are served by the router's routes, built once every
		// route is bound.
		h := &handler{mux: sync.OnceValues(se.Router.BuildMux)}
		service.Bind(se.Router, deps, []service.Route{{
			Name: "batch", Fn: h.batch,
			Limit: &service.Limit{Requests: 25, Window: time.Minute},

			// Calls run as the batch's session, which an API key cannot be.
			Middleware: []*hook.Handler[*core.RequestEvent]{auth.RequireAppSession()},
		}})
		return se.Next()
	})
}

type handler struct {
	mux func() (http.Handler, error)
}

// call is one entry of the requests field. Method is nil when it was not
// sent, which fails validation; an empty method is a call that is not
// permitted, as in the Node server.
type call struct {
	Method *string                    `json:"method"`
	Body   map[string]json.RawMessage `json:"body"`
}

// result is a call's response envelope.
type result struct {
	Status   int             `json:"status"`
	OK       bool            `json:"ok"`
	Data     json.RawMessage `json:"data,omitempty"`
	Policies json.RawMessage `json:"policies,omitempty"`
	Error    string          `json:"error,omitempty"`
	Message  string          `json:"message,omitempty"`
}

func (h *handler) batch(r *service.Request, b api.Body) error {
	calls, ok, err := api.Get[[]call](b, "requests")
	if err != nil {
		return err
	}
	switch {
	case !ok:
		return api.ValidationError("requests: Required")
	case len(calls) == 0:
		return api.ValidationError("requests: A batch must contain at least 1 request")
	case len(calls) > MaxRequests:
		return api.ValidationError("requests: A batch may contain at most %d requests", MaxRequests)
	}
	for i, c := range calls {
		if c.Method == nil {
			return api.ValidationError("requests.%d.method: Required", i)
		}
	}

	mux, err := h.mux()
	if err != nil {
		return err
	}
	data := make([]result, len(calls))
	for i, c := range calls {
		if data[i], err = dispatch(r.E, mux, *c.Method, c.Body); err != nil {
			return err
		}
	}
	return api.OK(r.E, map[string]any{"data": data})
}

// dispatch runs one call through its route, as the parent request. A call
// that fails, however it fails, is reported in its own result, so the
// results of the calls that ran before it are not lost.
func dispatch(parent *core.RequestEvent, mux http.Handler, method string, b map[string]json.RawMessage) (result, error) {
	if !slices.Contains(Methods, method) {
		return result{
			Status: http.StatusBadRequest, Error: "invalid_request",
			Message: "Method not permitted in batch: " + method,
		}, nil
	}

	// The batch's credential is the actor of every call, so a token in a
	// call's body must not authenticate it as someone else.
	delete(b, "token")
	body, err := json.Marshal(b)
	if err != nil {
		return result{}, err
	}
	req := httptest.NewRequestWithContext(parent.Request.Context(), http.MethodPost, "/api/"+method, bytes.NewReader(body))
	req.Header = parent.Request.Header.Clone()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Del("Content-Length")
	req.Host, req.RemoteAddr, req.TLS = parent.Request.Host, parent.Request.RemoteAddr, parent.Request.TLS

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var res result
	if raw := bytes.TrimSpace(rec.Body.Bytes()); len(raw) > 0 {
		if err := json.Unmarshal(raw, &res); err != nil {
			parent.App.Logger().Error("Batch call answered with a body that is not a JSON object",
				"method", method, "status", rec.Code, "error", err)
			return result{
				Status: http.StatusInternalServerError, Error: "internal_server_error", Message: "Internal error",
			}, nil
		}
	}
	res.Status, res.OK = rec.Code, rec.Code < http.StatusBadRequest
	return res, nil
}
