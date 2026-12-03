package documents

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Ports server/models/SearchQuery.test.ts (SearchQuery.record).
func TestSearchQueryRecord(t *testing.T) {
	app := testutil.App(t)
	// record saves a search of query by user (nil for none) in team, as an
	// API search when there is no user.
	record := func(t *testing.T, team, user *core.Record, query string, results int) {
		t.Helper()
		r := &service.Request{E: &core.RequestEvent{App: app}, Ctx: context.Background()}
		r.E.Request = httptest.NewRequest("POST", "/api/documents.search", nil)
		if user != nil {
			r.Actor = policy.NewActor(user, team)
			r.Ctx = reqctx.WithActor(r.Ctx, reqctx.Actor{UserID: user.Id, TeamID: team.Id})
		} else {
			r.Ctx = reqctx.WithActor(r.Ctx, reqctx.Actor{AuthType: "api"})
		}
		if err := recordSearchQuery(r, team.Id, "", query, results, 10*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	queries := func(t *testing.T, team *core.Record) []*core.Record {
		t.Helper()
		var out []*core.Record
		if err := app.RecordQuery("search_queries").AndWhere(dbx.HashExp{"teamId": team.Id}).OrderBy("createdAt ASC").All(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	n := 0
	newUser := func(t *testing.T) (*core.Record, *core.Record) {
		n++
		team := testutil.Team(t, app, "Team")
		return team, testutil.User(t, app, team, "user"+string(rune('a'+n))+"@acme.test", "member")
	}

	t.Run("updates the existing record when a query extends a recent one", func(t *testing.T) {
		team, user := newUser(t)
		record(t, team, user, "conf", 3)
		record(t, team, user, "conflue", 5)
		if qs := queries(t, team); len(qs) != 1 || qs[0].GetString("query") != "conflue" || qs[0].GetInt("results") != 5 {
			t.Fatalf("unexpected queries %v", qs)
		}
	})
	t.Run("updates the existing record when a query is shortened", func(t *testing.T) {
		team, user := newUser(t)
		record(t, team, user, "conflue", 5)
		record(t, team, user, "conf", 3)
		if qs := queries(t, team); len(qs) != 1 || qs[0].GetString("query") != "conf" {
			t.Fatalf("unexpected queries %v", qs)
		}
	})
	t.Run("creates a new record for an unrelated query", func(t *testing.T) {
		team, user := newUser(t)
		record(t, team, user, "conflue", 5)
		record(t, team, user, "database", 2)
		if qs := queries(t, team); len(qs) != 2 {
			t.Fatalf("expected 2 queries, got %d", len(qs))
		}
	})
	t.Run("does not collapse queries from different scopes", func(t *testing.T) {
		team, a := newUser(t)
		b := testutil.User(t, app, team, "other@acme.test", "member")
		record(t, team, a, "conf", 1)
		record(t, team, b, "conflue", 1)
		if qs := queries(t, team); len(qs) != 2 {
			t.Fatalf("expected 2 queries, got %d", len(qs))
		}
	})
	t.Run("does not collapse when there is no user or share to scope by", func(t *testing.T) {
		team := testutil.Team(t, app, "Team")
		record(t, team, nil, "conf", 1)
		record(t, team, nil, "conflue", 1)
		if qs := queries(t, team); len(qs) != 2 {
			t.Fatalf("expected 2 queries, got %d", len(qs))
		}
	})
	t.Run("creates a new record once the recency window has passed", func(t *testing.T) {
		team, user := newUser(t)
		record(t, team, user, "conf", 1)
		first := queries(t, team)[0]
		old := types.NowDateTime().Add(-searchQueryWindow - time.Second).String()
		if _, err := app.DB().Update("search_queries", dbx.Params{"createdAt": old}, dbx.HashExp{"id": first.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
		record(t, team, user, "conflue", 1)
		if qs := queries(t, team); len(qs) != 2 {
			t.Fatalf("expected 2 queries, got %d", len(qs))
		}
	})
}
