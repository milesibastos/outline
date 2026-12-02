package service_test

import (
	"testing"

	"github.com/pocketbase/pocketbase/apis"

	"github.com/milesibastos/outline/pocketbase/internal/api"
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
