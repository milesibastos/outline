package collections_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/fileoperations"
	"github.com/milesibastos/outline/pocketbase/internal/fractional"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// env is an app with the collections endpoints, shared by the subtests of
// a Node describe block. Like Outline's factories, every subtest builds its
// own workspace, so subtests do not see each other's records.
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

var (
	// testDoc is a ProseMirror document with one paragraph, "Test".
	testDoc = map[string]any{"type": "doc", "content": []any{
		map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "Test"}}},
	}}

	// tooLongReason is one character over DeprecationValidation.maxReasonLength.
	tooLongReason = strings.Repeat("x", collections.MaxReasonLength+1)
)

// invalidPermission is zod's error for a permission key outside
// CollectionPermission, null included when the key is .optional().
const invalidPermission = `permission: Invalid option: expected one of "read"|"read_write"|"admin"`

// with returns a copy of base with extra's keys set.
func with(base, extra map[string]any) map[string]any {
	out := maps.Clone(base)
	if out == nil {
		out = map[string]any{}
	}
	maps.Copy(out, extra)
	return out
}

// team is buildTeam.
func (e *env) team(t *testing.T, data map[string]any) *core.Record {
	t.Helper()
	e.n++
	return testutil.Save(t, e.app, "teams", with(map[string]any{"name": fmt.Sprintf("Team %d", e.n)}, data))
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
		maps.Copy(values, d)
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
	values := with(map[string]any{
		"name":        fmt.Sprintf("Collection %d", e.n),
		"description": "A collection",
		"teamId":      team.Id,
		"createdById": creator.Id,
		"urlId":       urls.NewURLID(),
		"permission":  "read_write",
		"sort":        collections.ColumnSort(),
	}, data)
	if _, ok := values["archivedAt"]; ok && values["archivedById"] == nil {
		values["archivedById"] = creator.Id
	}
	if values["index"] == nil {
		first, err := collections.FirstIndexOfTeam(e.app, team.Id)
		if err != nil {
			t.Fatal(err)
		}
		if values["index"], err = fractional.Between("", first); err != nil {
			t.Fatal(err)
		}
	}
	c := testutil.Save(t, e.app, "collections", values)
	if err := collections.EnsureManager(context.Background(), e.app, c.Id, creator.Id); err != nil {
		t.Fatal(err)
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
	return with(map[string]any{"archivedAt": types.NowDateTime()}, extra)
}

// addUser is UserMembership.create on a collection.
func (e *env) addUser(t *testing.T, c, user *core.Record, permission string) *core.Record {
	t.Helper()
	return testutil.Save(t, e.app, "user_permissions", map[string]any{
		"outlineCollectionId": c.Id, "userId": user.Id, "permission": permission, "createdById": user.Id,
	})
}

// membership returns the user's membership of the collection, or nil.
func (e *env) membership(t *testing.T, collectionID string, user *core.Record) *core.Record {
	t.Helper()
	m, err := collections.FindMembership(e.app, collections.UserMember, collections.CollectionScope(collectionID), user.Id)
	if err != nil {
		t.Fatal(err)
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
	creator := e.user(t, team, "member")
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

func (e *env) reload(t *testing.T, r *core.Record) *core.Record {
	t.Helper()
	got, err := e.app.FindRecordById(r.Collection().Name, r.Id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// ownerEvents returns the collection's add_owner and remove_owner events,
// as name and user pairs, oldest first.
func (e *env) ownerEvents(t *testing.T, collectionID string) [][2]string {
	t.Helper()
	var evs []*core.Record
	err := e.app.RecordQuery("events").
		AndWhere(dbx.HashExp{"outlineCollectionId": collectionID, "name": []any{"collections.add_owner", "collections.remove_owner"}}).
		OrderBy("createdAt ASC", "rowid ASC").All(&evs)
	if err != nil {
		t.Fatal(err)
	}
	out := make([][2]string, len(evs))
	for i, ev := range evs {
		out[i] = [2]string{ev.GetString("name"), ev.GetString("userId")}
	}
	return out
}

// expectUnauthenticated is the "should require authentication" case of
// every endpoint.
func (e *env) expectUnauthenticated(t *testing.T, path string) {
	t.Helper()
	res := testutil.Anonymous(t, e.handler).Post(path, nil).ExpectError(t, http.StatusUnauthorized, "Authentication required")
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

// expectListed checks the ids a list response holds, in order.
func expectListed(t *testing.T, res testutil.Response, want ...string) {
	t.Helper()
	if got := ids(res.List()); !slices.Equal(got, want) {
		t.Fatalf("listed %v, want %v", got, want)
	}
}

// expectPolicies checks that the response has n policies and that the
// first allows each of the abilities.
func expectPolicies(t *testing.T, res testutil.Response, n int, allowed ...string) {
	t.Helper()
	policies := testutil.List(res.JSON["policies"])
	if len(policies) != n {
		t.Fatalf("expected %d policies, got %v", n, res.JSON["policies"])
	}
	for _, ability := range allowed {
		if !truthy(abilities(t, res, 0)[ability]) {
			t.Fatalf("expected %s, got %v", ability, res.JSON["policies"])
		}
	}
}

// first returns the first object of a decoded JSON array, and fails the
// test when there is none.
func first(t *testing.T, v any) map[string]any {
	t.Helper()
	items := testutil.List(v)
	if len(items) == 0 {
		t.Fatalf("expected an item, got %v", v)
	}
	return items[0]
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
	policies := testutil.List(res.JSON["policies"])
	if len(policies) <= i {
		t.Fatalf("expected policy %d, got %v", i, res.JSON["policies"])
	}
	a, _ := policies[i]["abilities"].(map[string]any)
	return a
}

// truthy is JavaScript's truthiness for decoded JSON.
func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0
	}
	return true
}

func archivedByID(c map[string]any) any {
	by, _ := c["archivedBy"].(map[string]any)
	return by["id"]
}
