package collections_test

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/fileoperations"
	"github.com/milesibastos/outline/pocketbase/internal/fractional"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// env is one app shared by the subtests of a Node describe block. Like
// Outline's factories, every subtest builds its own workspace, so subtests
// do not see each other's records.
type env struct {
	app       core.App
	handler   http.Handler
	collab    *content.Stub
	jobs      *testutil.Jobs
	published *published
	n         int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	app := testutil.App(t)
	e := &env{app: app, collab: &content.Stub{}, jobs: &testutil.Jobs{}, published: &published{}}
	deps := service.Deps{Content: e.collab, Collab: e.collab, Jobs: e.jobs, Events: e.published}
	events.Register(app, deps.Events, slices.Concat(collections.Audited, fileoperations.Audited)...)
	collections.Register(app, deps)
	e.handler = testutil.Handler(t, app)
	return e
}

// team is buildTeam.
func (e *env) team(t *testing.T, data map[string]any) *core.Record {
	t.Helper()
	e.n++
	values := map[string]any{"name": fmt.Sprintf("Team %d", e.n)}
	for k, v := range data {
		values[k] = v
	}
	return testutil.Save(t, e.app, "teams", values)
}

// user is buildUser (role "member"), buildAdmin, buildViewer or
// buildGuestUser, in team, or in a new workspace when team is nil.
func (e *env) user(t *testing.T, team *core.Record, role string, data ...map[string]any) *core.Record {
	t.Helper()
	if team == nil {
		team = e.team(t, nil)
	}
	e.n++
	email := fmt.Sprintf("user%d@example.test", e.n)
	values := map[string]any{"name": email, "email": email, "teamId": team.Id, "role": role}
	for _, d := range data {
		for k, v := range d {
			values[k] = v
		}
	}
	return testutil.Save(t, e.app, "users", values)
}

func (e *env) teamOf(t *testing.T, user *core.Record) *core.Record {
	t.Helper()
	team, err := e.app.FindRecordById("teams", user.GetString("teamId"))
	if err != nil {
		t.Fatal(err)
	}
	return team
}

// collection is buildCollection: a collection of team (a new one when nil)
// created by creator (a new member when nil), open to the workspace unless
// data sets permission, with the Collection model's create hooks: an index
// before the team's first collection (setIndex) and the manage permission
// for its creator (onAfterCreate).
func (e *env) collection(t *testing.T, team, creator *core.Record, data map[string]any) *core.Record {
	t.Helper()
	switch {
	case team == nil && creator != nil:
		team = e.teamOf(t, creator)
	case team == nil:
		team = e.team(t, nil)
	}
	if creator == nil {
		creator = e.user(t, team, "member")
	}
	e.n++
	values := map[string]any{
		"name":        fmt.Sprintf("Collection %d", e.n),
		"description": "A collection",
		"teamId":      team.Id,
		"createdById": creator.Id,
		"urlId":       urls.NewURLID(),
		"permission":  "read_write",
		"sort":        map[string]any{"field": "title", "direction": "asc"},
	}
	for k, v := range data {
		values[k] = v
	}
	if _, ok := values["archivedAt"]; ok && values["archivedById"] == nil {
		values["archivedById"] = creator.Id
	}
	if values["index"] == nil {
		var first string
		err := e.app.DB().Select("index").From("collections").
			Where(dbx.HashExp{"teamId": team.Id, "deletedAt": ""}).AndWhere(dbx.NewExp("[[index]] != ''")).
			OrderBy("[[index]] ASC").Limit(1).Row(&first)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		if values["index"], err = fractional.Between("", first); err != nil {
			t.Fatal(err)
		}
	}
	c := testutil.Save(t, e.app, "collections", values)
	if e.membership(c, creator) == nil {
		e.addUser(t, c, creator, "admin")
	}
	return c
}

// personal is buildPersonalCollection.
func (e *env) personal(t *testing.T, owner *core.Record) *core.Record {
	t.Helper()
	return e.collection(t, nil, owner, map[string]any{"name": "Personal", "ownerId": owner.Id, "permission": ""})
}

// archived returns the data of an archived collection, with extra.
func archived(extra map[string]any) map[string]any {
	data := map[string]any{"archivedAt": types.NowDateTime()}
	for k, v := range extra {
		data[k] = v
	}
	return data
}

// addUser is UserMembership.create on a collection.
func (e *env) addUser(t *testing.T, c, user *core.Record, permission string) *core.Record {
	t.Helper()
	return testutil.Save(t, e.app, "user_permissions", map[string]any{
		"outlineCollectionId": c.Id, "userId": user.Id, "permission": permission, "createdById": user.Id,
	})
}

// membership returns the user's membership of the collection, or nil.
func (e *env) membership(c, user *core.Record) *core.Record {
	m := &core.Record{}
	err := e.app.RecordQuery("user_permissions").
		AndWhere(dbx.HashExp{"outlineCollectionId": c.Id, "userId": user.Id}).Limit(1).One(m)
	if err != nil {
		return nil
	}
	return m
}

// group is buildGroup, with its members.
func (e *env) group(t *testing.T, team *core.Record, name string, members ...*core.Record) *core.Record {
	t.Helper()
	if team == nil {
		team = e.team(t, nil)
	}
	if name == "" {
		e.n++
		name = fmt.Sprintf("Group %d", e.n)
	}
	creator := e.user(t, team, "admin")
	g := testutil.Save(t, e.app, "groups", map[string]any{"name": name, "teamId": team.Id, "createdById": creator.Id})
	for _, u := range members {
		testutil.Save(t, e.app, "group_users", map[string]any{"groupId": g.Id, "userId": u.Id, "createdById": u.Id})
	}
	return g
}

// addGroup is GroupMembership.create on a collection.
func (e *env) addGroup(t *testing.T, c, group *core.Record, permission string) *core.Record {
	t.Helper()
	return testutil.Save(t, e.app, "group_permissions", map[string]any{
		"outlineCollectionId": c.Id, "groupId": group.Id, "permission": permission, "createdById": c.GetString("createdById"),
	})
}

func (e *env) as(t *testing.T, user *core.Record) *testutil.Client {
	return testutil.NewClient(t, e.app, e.handler, user)
}

func (e *env) anonymous(t *testing.T) *testutil.Client {
	return testutil.Anonymous(t, e.handler)
}

func (e *env) reload(t *testing.T, r *core.Record) *core.Record {
	t.Helper()
	got, err := e.app.FindRecordById(r.Collection().Name, r.Id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// count counts the records of table that match where.
func (e *env) count(t *testing.T, table string, where dbx.Expression) int {
	return testutil.Count(t, e.app, table, where)
}

// expectUnauthenticated is the "should require authentication" case of
// every endpoint.
func (e *env) expectUnauthenticated(t *testing.T, path string) {
	t.Helper()
	res := e.anonymous(t).Post(path, nil).ExpectError(t, http.StatusUnauthorized, "Authentication required")
	if res.JSON["error"] != "authentication_required" || res.JSON["ok"] != false {
		t.Fatalf("unexpected body %v", res.JSON)
	}
}

// expectForbidden checks the authorization_error body of Outline's
// snapshots.
func expectForbidden(t *testing.T, res testutil.Response) {
	t.Helper()
	res.ExpectError(t, http.StatusForbidden, "Authorization error")
	if res.JSON["error"] != "authorization_error" {
		t.Fatalf("unexpected body %v", res.JSON)
	}
}

func ids(items []map[string]any) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i], _ = it["id"].(string)
	}
	return out
}

func abilities(t *testing.T, res testutil.Response, i int) map[string]any {
	t.Helper()
	policies, _ := res.JSON["policies"].([]any)
	if len(policies) <= i {
		t.Fatalf("expected policy %d, got %v", i, res.JSON["policies"])
	}
	return policies[i].(map[string]any)["abilities"].(map[string]any)
}

func list(v any) []map[string]any {
	items, _ := v.([]any)
	out := make([]map[string]any, len(items))
	for i, it := range items {
		out[i], _ = it.(map[string]any)
	}
	return out
}
