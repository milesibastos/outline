package onboarding_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/onboarding"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// setup registers the API routes the onboarding calls and returns the
// Welcome function with the guides of root, a user, and its session.
func setup(t *testing.T, root string) (app core.App, welcome func(*core.RequestEvent, string) error, user *core.Record, token string) {
	t.Helper()
	app = testutil.App(t)
	stub := &content.Stub{}
	deps := service.Deps{Content: stub, Collab: stub, Jobs: &testutil.Jobs{}}.WithDefaults(app)
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited)...)
	collections.Register(app, deps)
	documents.Register(app, deps)
	welcome = onboarding.Register(app, onboarding.Config{Root: root})
	testutil.Handler(t, app)

	team := testutil.Team(t, app, "Acme")
	user = testutil.User(t, app, team, "ada@acme.test", "admin")
	return app, welcome, user, testutil.Session(t, app, user)
}

// signInRequest is the request of a sign-in callback, with the cookie of
// another session the onboarding must not use.
func signInRequest(app core.App) *core.RequestEvent {
	e := &core.RequestEvent{App: app}
	e.Request = httptest.NewRequest(http.MethodGet, "http://outline.test/auth/oidc.callback", nil)
	e.Request.AddCookie(&http.Cookie{Name: "accessToken", Value: "another-session"})
	return e
}

// "should create a new user and team": the workspace gets one collection,
// the Welcome guide.
func TestWelcomeCollection(t *testing.T) {
	app, welcome, user, token := setup(t, "../../..")
	if err := welcome(signInRequest(app), token); err != nil {
		t.Fatal(err)
	}

	cols, err := app.FindAllRecords("collections", dbx.HashExp{"teamId": user.GetString("teamId")})
	if err != nil || len(cols) != 1 {
		t.Fatalf("expected 1 collection, got %d (%v)", len(cols), err)
	}
	c := cols[0]
	if c.GetString("name") != "Welcome" || c.GetString("permission") != "read_write" || c.GetString("createdById") != user.Id {
		t.Fatalf("unexpected collection: %v", c.FieldsData())
	}
	if !strings.Contains(c.GetString("description"), "what Outline is all about") {
		t.Fatalf("description = %q", c.GetString("description"))
	}

	docs, err := app.FindAllRecords("documents", dbx.HashExp{"outlineCollectionId": c.Id})
	if err != nil || len(docs) != len(onboarding.Titles) {
		t.Fatalf("expected %d documents, got %d (%v)", len(onboarding.Titles), len(docs), err)
	}
	for _, d := range docs {
		if d.GetDateTime("publishedAt").IsZero() || !d.GetBool("isWelcome") || d.GetString("createdById") != user.Id || d.GetString("text") == "" {
			t.Fatalf("unexpected document %q: %v", d.GetString("title"), d.FieldsData())
		}
	}

	// Each guide is published at the top, so the last one comes first.
	c, err = app.FindRecordById("collections", c.Id)
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, n := range documents.Structure(c) {
		titles = append(titles, n.Title)
	}
	want := slices.Clone(onboarding.Titles)
	slices.Reverse(want)
	if !slices.Equal(titles, want) {
		t.Fatalf("structure = %v, want %v", titles, want)
	}
}

// The guides are stored as written: Node creates them without the
// documents.create route, so a bare video URL does not become a link.
func TestWelcomeGuidesAsWritten(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "server", "onboarding")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const text = "Watch:\n\nhttps://www.youtube.com/watch?v=dQw4w9WgXcQ"
	for _, title := range onboarding.Titles {
		if err := os.WriteFile(filepath.Join(dir, title+".md"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	app, welcome, user, token := setup(t, root)
	if err := welcome(signInRequest(app), token); err != nil {
		t.Fatal(err)
	}

	docs, err := app.FindAllRecords("documents", dbx.HashExp{"createdById": user.Id})
	if err != nil || len(docs) != len(onboarding.Titles) {
		t.Fatalf("expected %d documents, got %d (%v)", len(onboarding.Titles), len(docs), err)
	}
	for _, d := range docs {
		if got := d.GetString("text"); got != text {
			t.Fatalf("text of %q = %q, want %q", d.GetString("title"), got, text)
		}
	}
}

// Without the guides nothing is created.
func TestWelcomeWithoutGuides(t *testing.T) {
	app, welcome, user, token := setup(t, t.TempDir())
	if err := welcome(signInRequest(app), token); err == nil {
		t.Fatal("expected an error without server/onboarding")
	}
	if n := testutil.Count(t, app, "collections", dbx.HashExp{"teamId": user.GetString("teamId")}); n != 0 {
		t.Fatalf("expected no collection, got %d", n)
	}
}
