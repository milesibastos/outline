package service_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Only PocketBase's own routes are taken over: a ported route bound twice
// still fails when the mux is built, rather than one silently winning.
func TestBindRejectsDuplicateRoute(t *testing.T) {
	app := testutil.App(t)
	stub := &content.Stub{}
	deps := service.Deps{Content: stub, Collab: stub, Jobs: &testutil.Jobs{}}.WithDefaults(app)
	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	routes := []service.Route{{Name: "things.update", Fn: func(*service.Request, api.Body) error { return nil }}}
	service.Bind(r, deps, routes)
	service.Bind(r, deps, routes)

	defer func() {
		if recover() == nil {
			t.Fatal("expected building the mux to panic on the duplicate route")
		}
	}()
	_, _ = r.BuildMux()
}

// A cookie session needs a CSRF token on the routes that change data, and
// not on the ones a read-only API key may call, as in verifyCSRFToken.
func TestCSRFOnlyOnRoutesThatChangeData(t *testing.T) {
	app := testutil.App(t)
	deps := service.Deps{SecretKey: "test-secret"}.WithDefaults(app)

	// Each route answers with the status the CSRF check should leave it.
	cases := map[string]int{
		"things.list":   http.StatusOK,
		"things.update": http.StatusForbidden,
		"things.create": http.StatusForbidden,
	}
	var routes []service.Route
	for name := range cases {
		routes = append(routes, service.Route{Name: name, Fn: func(r *service.Request, b api.Body) error {
			return r.E.NoContent(http.StatusOK)
		}})
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
	handler := testutil.Handler(t, app)
	user := testutil.User(t, app, testutil.Team(t, app, "Acme"), "ada@acme.com", "member")
	session := testutil.Session(t, app, user)

	for route, want := range cases {
		// A session cookie and a CSRF cookie, but no CSRF header.
		req := httptest.NewRequest(http.MethodPost, "/api/"+route, nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session})
		req.AddCookie(&http.Cookie{Name: api.CSRFCookieName, Value: "anything"})
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != want {
			t.Errorf("%s without a CSRF token: got %d, want %d", route, res.Code, want)
		}
		if want == http.StatusForbidden && !strings.Contains(res.Body.String(), `"csrf_error"`) {
			t.Errorf("%s without a CSRF token: got %s, want a csrf_error", route, res.Body.String())
		}
	}
}

// A call dispatched from a browser's request, such as the onboarding guides
// created at sign-in, still answers errors as JSON, which its caller reads.
func TestDispatchAsksForJSON(t *testing.T) {
	parent := httptest.NewRequest(http.MethodGet, "/auth/email.callback", nil)
	parent.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	var accept string
	mux := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { accept = r.Header.Get("Accept") })
	service.Dispatch(parent, mux, "documents.create", []byte("{}"), nil)
	if accept != "application/json" {
		t.Fatalf("dispatched with Accept %q", accept)
	}
}
