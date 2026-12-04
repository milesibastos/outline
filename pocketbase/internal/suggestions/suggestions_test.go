package suggestions

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// These tests mirror server/routes/api/suggestions/suggestions.test.ts.

type fixture struct {
	app     core.App
	handler http.Handler
	team    *core.Record
	h       *handlers
	n       int
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	deps := service.Deps{Content: stub, Collab: stub}.WithDefaults(app)
	h := &handlers{deps: deps, titles: documents.SearchTitles}
	register(app, deps, h)
	return &fixture{app: app, handler: testutil.Handler(t, app), team: testutil.Team(t, app, "Acme"), h: h}
}

// user creates a member of the fixture's team, with extra columns.
func (f *fixture) user(t *testing.T, role string, extra map[string]any) *core.Record {
	t.Helper()
	f.n++
	data := map[string]any{
		"name": fmt.Sprintf("User %d", f.n), "email": fmt.Sprintf("user%d@example.com", f.n),
		"teamId": f.team.Id, "role": role, "lastActiveAt": time.Now(),
	}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "users", data)
}

func (f *fixture) group(t *testing.T, name string, by *core.Record, members ...*core.Record) *core.Record {
	t.Helper()
	g := testutil.Save(t, f.app, "groups", map[string]any{"name": name, "teamId": f.team.Id, "createdById": by.Id})
	for _, m := range members {
		testutil.Save(t, f.app, "group_users", map[string]any{"groupId": g.Id, "userId": m.Id, "createdById": by.Id})
	}
	return g
}

func (f *fixture) collection(t *testing.T, name string, by *core.Record) *core.Record {
	t.Helper()
	f.n++
	return testutil.Save(t, f.app, "collections", map[string]any{
		"name": name, "teamId": f.team.Id, "createdById": by.Id, "permission": "read_write",
		"urlId": fmt.Sprintf("coll%06d", f.n), "index": "a",
	})
}

func (f *fixture) doc(t *testing.T, c, by *core.Record, title string) *core.Record {
	t.Helper()
	f.n++
	return testutil.Save(t, f.app, "documents", map[string]any{
		"title": title, "urlId": fmt.Sprintf("doc%07d", f.n), "teamId": f.team.Id,
		"createdById": by.Id, "lastModifiedById": by.Id, "outlineCollectionId": c.Id,
		"publishedAt": types.NowDateTime(), "content": content.EmptyDoc,
	})
}

func (f *fixture) mention(t *testing.T, as *core.Record, body map[string]any) map[string]any {
	t.Helper()
	res := testutil.NewClient(t, f.app, f.handler, as).Post("/api/suggestions.mention", body).Expect(t, http.StatusOK)
	return res.Data()
}

func ids(section any) []string {
	items, _ := section.([]any)
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = item.(map[string]any)["id"].(string)
	}
	return out
}

// "should return users and groups in the team"
func TestUsersAndGroups(t *testing.T) {
	f := setup(t)
	user := f.user(t, "member", nil)
	other := f.user(t, "member", map[string]any{"name": "Elizabeth"})
	group := f.group(t, "Elephants", user)

	data := f.mention(t, user, nil)
	if !slices.Contains(ids(data["users"]), other.Id) {
		t.Fatalf("users = %v, want %s", ids(data["users"]), other.Id)
	}
	if !slices.Contains(ids(data["groups"]), group.Id) {
		t.Fatalf("groups = %v, want %s", ids(data["groups"]), group.Id)
	}
}

// "should return users in the same group first"
func TestFamiliarUsersFirst(t *testing.T) {
	f := setup(t)
	user := f.user(t, "member", nil)
	other := f.user(t, "member", map[string]any{"name": "Anna"})
	teammate := f.user(t, "member", map[string]any{"name": "Zoe"})
	f.group(t, "Team", user, user, teammate)

	data := f.mention(t, user, nil)
	userIDs := ids(data["users"])
	if slices.Index(userIDs, teammate.Id) > slices.Index(userIDs, other.Id) {
		t.Fatalf("users = %v, want %s before %s", userIDs, teammate.Id, other.Id)
	}
	familiarity := data["familiarity"].(map[string]any)
	if score, _ := familiarity[teammate.Id].(float64); score <= 1 {
		t.Fatalf("familiarity of the teammate = %v, want > 1", familiarity[teammate.Id])
	}
	if _, ok := familiarity[other.Id]; ok {
		t.Fatalf("familiarity = %v, want none for %s", familiarity, other.Id)
	}
}

// FamiliarityHelper caps the score at 3, half a point per shared group.
func TestFamiliarityScore(t *testing.T) {
	f := setup(t)
	user := f.user(t, "member", nil)
	two := f.user(t, "member", nil)
	many := f.user(t, "member", nil)
	f.group(t, "One", user, user, two, many)
	f.group(t, "Two", user, user, two, many)
	for i := range 4 {
		f.group(t, fmt.Sprintf("More %d", i), user, user, many)
	}

	// A deleted group is not shared.
	deleted := f.group(t, "Deleted", user, user, two)
	deleted.Set("deletedAt", types.NowDateTime())
	if err := f.app.Save(deleted); err != nil {
		t.Fatal(err)
	}

	familiarity := f.mention(t, user, nil)["familiarity"].(map[string]any)
	if familiarity[two.Id] != 2.0 || familiarity[many.Id] != 3.0 {
		t.Fatalf("familiarity = %v, want 2 for two groups and 3 for six", familiarity)
	}
}

// "should not return familiarity for a user in no group"
func TestNoFamiliarity(t *testing.T) {
	f := setup(t)
	user := f.user(t, "member", nil)
	f.user(t, "member", nil)

	if got := f.mention(t, user, nil)["familiarity"].(map[string]any); len(got) != 0 {
		t.Fatalf("familiarity = %v, want {}", got)
	}
}

// "should not return users or groups for a guest"
func TestGuest(t *testing.T) {
	f := setup(t)
	user := f.user(t, "member", nil)
	f.user(t, "member", map[string]any{"name": "Elizabeth"})
	f.group(t, "Elephants", user)
	guest := f.user(t, "guest", nil)

	data := f.mention(t, guest, nil)
	if len(ids(data["users"])) != 0 || len(ids(data["groups"])) != 0 {
		t.Fatalf("users = %v, groups = %v, want none", data["users"], data["groups"])
	}
}

// "should not allow a guest to probe for users by email"
func TestGuestEmailProbe(t *testing.T) {
	f := setup(t)
	other := f.user(t, "member", nil)
	guest := f.user(t, "guest", nil)

	if got := ids(f.mention(t, guest, map[string]any{"query": other.GetString("email")})["users"]); len(got) != 0 {
		t.Fatalf("users = %v, want none", got)
	}
}

// "should not match the query against emails when emailDisplay is none"
func TestEmailDisplayNone(t *testing.T) {
	f := setup(t)
	f.team.Set("preferences", map[string]any{"emailDisplay": "none"})
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	user := f.user(t, "member", nil)
	f.user(t, "member", map[string]any{"name": "Jane Doe", "email": "secret.jane@example.com"})

	if got := ids(f.mention(t, user, map[string]any{"query": "secret.jane"})["users"]); len(got) != 0 {
		t.Fatalf("users = %v, want none", got)
	}
}

// Members match users by email by default, and see the emails.
func TestQueryMatchesEmail(t *testing.T) {
	f := setup(t)
	user := f.user(t, "member", nil)
	jane := f.user(t, "member", map[string]any{"name": "Jane Doe", "email": "secret.jane@example.com"})
	f.user(t, "member", map[string]any{"name": "Suspended", "email": "secret.sus@example.com", "suspendedAt": types.NowDateTime()})

	users := f.mention(t, user, map[string]any{"query": "SECRET"})["users"].([]any)
	if got := ids(users); !slices.Equal(got, []string{jane.Id}) {
		t.Fatalf("users = %v, want only %s", got, jane.Id)
	}
	if email := users[0].(map[string]any)["email"]; email != "secret.jane@example.com" {
		t.Fatalf("email = %v", email)
	}
}

// "should return the other sections when a section is too slow"
func TestSlowSection(t *testing.T) {
	f := setup(t)
	user := f.user(t, "member", nil)
	other := f.user(t, "member", map[string]any{"name": "Elizabeth"})
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	f.h.titles = func(context.Context, *service.Request, string, int, int) ([]*policy.Document, error) {
		<-stuck
		return nil, nil
	}

	data := f.mention(t, user, nil)
	if got := ids(data["documents"]); len(got) != 0 {
		t.Fatalf("documents = %v, want none", got)
	}
	if !slices.Contains(ids(data["users"]), other.Id) {
		t.Fatalf("users = %v, want %s", ids(data["users"]), other.Id)
	}
}

// "should present collections"
func TestCollections(t *testing.T) {
	f := setup(t)
	user := f.user(t, "member", nil)
	c := f.collection(t, "Elephants", user)
	f.collection(t, "Giraffes", user)

	collections := f.mention(t, user, map[string]any{"query": "eleph"})["collections"].([]any)
	if got := ids(collections); !slices.Equal(got, []string{c.Id}) {
		t.Fatalf("collections = %v, want %s", got, c.Id)
	}
	found := collections[0].(map[string]any)
	if found["url"] != "/collection/elephants-"+c.GetString("urlId") {
		t.Fatalf("url = %v", found["url"])
	}
	if _, ok := found["data"]; ok {
		t.Fatal("data was presented")
	}
	if _, ok := found["content"]; ok {
		t.Fatal("content was presented")
	}
}

// Documents are published titles that match, without archived ones.
func TestDocuments(t *testing.T) {
	f := setup(t)
	user := f.user(t, "member", nil)
	c := f.collection(t, "Zoo", user)
	match := f.doc(t, c, user, "Elephant facts")
	f.doc(t, c, user, "Giraffe facts")
	archived := f.doc(t, c, user, "Elephant history")
	archived.Set("archivedAt", types.NowDateTime())
	if err := f.app.Save(archived); err != nil {
		t.Fatal(err)
	}
	draft := f.doc(t, c, user, "Elephant draft")
	draft.Set("publishedAt", "")
	if err := f.app.Save(draft); err != nil {
		t.Fatal(err)
	}

	if got := ids(f.mention(t, user, map[string]any{"query": "elephant"})["documents"]); !slices.Equal(got, []string{match.Id}) {
		t.Fatalf("documents = %v, want %s", got, match.Id)
	}
}

// "should require authentication"
func TestRequiresAuthentication(t *testing.T) {
	f := setup(t)
	req := httptest.NewRequest(http.MethodPost, "/api/suggestions.mention", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestWithin(t *testing.T) {
	ctx := context.Background()
	want := map[string]any{"users": []any{}}
	out, err := within(ctx, time.Second, func(context.Context) (map[string]any, error) { return want, nil })
	if len(out) != 1 || err != nil {
		t.Fatalf("within = %v, %v", out, err)
	}
	_, err = within(ctx, time.Millisecond, func(ctx context.Context) (map[string]any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if !errors.Is(err, errTimedOut) {
		t.Fatalf("err = %v, want errTimedOut", err)
	}
	boom := errors.New("boom")
	if _, err = within(ctx, time.Second, func(context.Context) (map[string]any, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}

	// A panic is an error, not a crash of the server.
	_, err = within(ctx, time.Second, func(context.Context) (map[string]any, error) { panic("kaboom") })
	if err == nil || !strings.Contains(err.Error(), "kaboom") {
		t.Fatalf("err = %v, want the panic", err)
	}
}

// The query may be left out but not null (z.string().optional()).
func TestNullQuery(t *testing.T) {
	f := setup(t)
	user := f.user(t, "member", nil)
	testutil.NewClient(t, f.app, f.handler, user).Post("/api/suggestions.mention", map[string]any{"query": nil}).
		Expect(t, http.StatusBadRequest)
}
