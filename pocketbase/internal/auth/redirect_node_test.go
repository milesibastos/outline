package auth_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Ports of server/routes/auth/index.test.ts, describe "auth/redirect": where
// GET /auth/redirect sends the user after exchanging a transfer token.
func TestAuthRedirectNode(t *testing.T) {
	// redirect exchanges a transfer token of a new user of team and returns
	// where the app sent the browser.
	redirect := func(t *testing.T, e *env, team *core.Record) string {
		t.Helper()
		user := testutil.User(t, e.app, team, "user@example.com", "member")
		testutil.Session(t, e.app, user)
		token, err := auth.NewTransferToken(user, "oidc")
		if err != nil {
			t.Fatal(err)
		}
		res, err := e.browser().Get(e.srv.URL + "/auth/redirect?" + url.Values{"token": {token}}.Encode())
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusFound {
			t.Fatalf("expected 302, got %d", res.StatusCode)
		}
		return res.Header.Get("Location")
	}

	t.Run("should redirect to home", func(t *testing.T) {
		e := setup(t, auth.Config{})
		team := testutil.Team(t, e.app, "Acme")
		if loc := redirect(t, e, team); !strings.HasSuffix(loc, "/home") {
			t.Fatalf("expected /home, got %q", loc)
		}
	})

	t.Run("should redirect to first collection", func(t *testing.T) {
		e := setup(t, auth.Config{})
		team := testutil.Team(t, e.app, "Acme")
		admin := testutil.User(t, e.app, team, "admin@example.com", "admin")
		collection := testutil.Collection(t, e.app, admin, "Engineering", "read_write")
		if loc := redirect(t, e, team); !strings.Contains(loc, collectionPath(collection)) {
			t.Fatalf("expected the collection's path, got %q", loc)
		}
	})
}

// TestSignInLanding covers the end of signIn in
// server/utils/authentication.ts, which Node has no test for: the team's
// default collection, else the first collection's recent documents for a
// user who never viewed a document, else /home.
func TestSignInLanding(t *testing.T) {
	e := setup(t, auth.Config{})
	expect := func(want, why string) {
		t.Helper()
		if loc := e.browser().signIn(ada); loc != want {
			t.Fatalf("%s: expected %q, got %q", why, want, loc)
		}
	}
	expect("/home", "without collections")
	user, err := e.app.FindFirstRecordByData("users", "email", ada.Email)
	if err != nil {
		t.Fatal(err)
	}
	team, err := e.app.FindRecordById("teams", user.GetString("teamId"))
	if err != nil {
		t.Fatal(err)
	}

	// A private collection the user is not a member of and a personal
	// collection are not in the user's sidebar.
	other := testutil.User(t, e.app, team, "other@example.com", "member")
	testutil.Collection(t, e.app, other, "Private", "")
	personal := testutil.Save(t, e.app, "collections", map[string]any{
		"teamId": team.Id, "name": "Mine", "ownerId": user.Id, "urlId": urls.NewURLID(), "index": "0",
	})
	expect("/home", "without a collection in the sidebar")

	// The first collection in sidebar order, unindexed ones last.
	testutil.Collection(t, e.app, user, "Unindexed", "read")
	second := testutil.Collection(t, e.app, user, "Second", "read")
	testutil.Set(t, e.app, second, "index", "b")
	first := testutil.Collection(t, e.app, user, "First", "read")
	testutil.Set(t, e.app, first, "index", "a")
	firstRecent := collectionPath(first) + "/recent"
	expect(firstRecent, "a user who never viewed a document")

	doc := testutil.Document(t, e.app, first, user, "Doc", nil)
	view := testutil.Save(t, e.app, "views", map[string]any{"userId": user.Id, "documentId": doc.Id, "count": 1})
	expect("/home", "after viewing a document")
	if err := e.app.Delete(view); err != nil {
		t.Fatal(err)
	}

	// The team's default collection wins, unless it is personal or deleted.
	testutil.Set(t, e.app, team, "defaultCollectionId", second.Id)
	expect(collectionPath(second), "the default collection")
	testutil.Set(t, e.app, team, "defaultCollectionId", personal.Id)
	expect(firstRecent, "a personal default collection")
	testutil.Set(t, e.app, team, "defaultCollectionId", second.Id)
	if _, err := records.SoftDelete(e.app, "collections", dbx.HashExp{"id": second.Id}); err != nil {
		t.Fatal(err)
	}
	expect(firstRecent, "a deleted default collection")
}

func collectionPath(c *core.Record) string {
	return urls.CollectionPath(c.GetString("name"), c.GetString("urlId"))
}
