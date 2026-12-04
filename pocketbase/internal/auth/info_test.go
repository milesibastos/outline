package auth_test

import (
	"net/http"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// The tests in this file port the #auth.info tests of
// server/routes/api/auth/auth.test.ts.

// ids returns the "id" of each object in the list.
func ids(list any) []string {
	items, _ := list.([]any)
	out := make([]string, len(items))
	for i, item := range items {
		m, _ := item.(map[string]any)
		out[i], _ = m["id"].(string)
	}
	return out
}

func TestAuthInfo(t *testing.T) {
	e := setup(t, auth.Config{DefaultLanguage: "en_US"})
	b := e.browser()
	b.signIn(ada)
	user := onlyRecord(t, e.app, "users", nil)
	teamID := user.GetString("teamId")

	// Another workspace with a user of the same email, an unrelated one,
	// and one where Ada's user was deleted.
	team2 := testutil.Team(t, e.app, "Beta")
	ada2 := testutil.User(t, e.app, team2, "ada@acme.com", "member")
	testutil.User(t, e.app, testutil.Team(t, e.app, "Gamma"), "grace@acme.com", "member")
	deletedUser := testutil.User(t, e.app, testutil.Team(t, e.app, "Delta"), "ada@acme.com", "member")
	deletedUser.Set("deletedAt", types.NowDateTime())
	if err := e.app.Save(deletedUser); err != nil {
		t.Fatal(err)
	}

	// Ada is in one group of her workspace; a deleted group and a group of
	// another workspace are left out.
	group := testutil.Save(t, e.app, "groups", map[string]any{"teamId": teamID, "name": "Engineering", "createdById": user.Id})
	testutil.Save(t, e.app, "group_users", map[string]any{"groupId": group.Id, "userId": user.Id, "permission": "admin", "createdById": user.Id})
	deleted := testutil.Save(t, e.app, "groups", map[string]any{"teamId": teamID, "name": "Old", "createdById": user.Id, "deletedAt": types.NowDateTime()})
	testutil.Save(t, e.app, "group_users", map[string]any{"groupId": deleted.Id, "userId": user.Id, "permission": "member", "createdById": user.Id})
	other := testutil.Save(t, e.app, "groups", map[string]any{"teamId": team2.Id, "name": "Beta", "createdById": ada2.Id})
	testutil.Save(t, e.app, "group_users", map[string]any{"groupId": other.Id, "userId": user.Id, "permission": "member", "createdById": ada2.Id})

	// Ada is a member of her workspace, so only her group admin permission
	// lets her update the group.
	user.Set("role", "member")
	if err := e.app.Save(user); err != nil {
		t.Fatal(err)
	}

	status, body := b.post("/api/auth.info")
	if status != http.StatusOK || body["ok"] != true || body["status"] != float64(http.StatusOK) {
		t.Fatalf("auth.info: %d %v", status, body)
	}
	data := body["data"].(map[string]any)

	if field(data, "user", "name") != "Ada" || field(data, "user", "email") != "ada@acme.com" || field(data, "user", "language") != "en_US" {
		t.Fatalf("unexpected user %v", data["user"])
	}
	team := data["team"].(map[string]any)
	if team["id"] != teamID || team["url"] == "" {
		t.Fatalf("unexpected team %v", team)
	}
	if domains, ok := team["allowedDomains"].([]any); !ok || len(domains) != 0 {
		t.Fatalf("expected no allowed domains, got %v", team["allowedDomains"])
	}

	// Ada's own workspace is the one she is signed in to.
	available, _ := data["availableTeams"].([]any)
	want := []struct {
		id       string
		signedIn bool
	}{{teamID, true}, {team2.Id, false}}
	if len(available) != len(want) {
		t.Fatalf("unexpected available teams %v", available)
	}
	for i, w := range want {
		if m := available[i].(map[string]any); m["id"] != w.id || m["isSignedIn"] != w.signedIn {
			t.Fatalf("unexpected available team %d: %v", i, m)
		}
	}

	if got := ids(data["groups"]); len(got) != 1 || got[0] != group.Id {
		t.Fatalf("unexpected groups %v", got)
	}
	if g := data["groups"].([]any)[0].(map[string]any); g["memberCount"] != float64(1) {
		t.Fatalf("unexpected group %v", g)
	}
	groupUsers, _ := data["groupUsers"].([]any)
	if len(groupUsers) != 1 {
		t.Fatalf("unexpected group users %v", data["groupUsers"])
	}
	if gu := groupUsers[0].(map[string]any); gu["groupId"] != group.Id || gu["permission"] != "admin" || field(gu, "user", "id") != user.Id {
		t.Fatalf("unexpected group user %v", gu)
	}

	// Policies for the workspace, the user and each group, in that order.
	if got := ids(body["policies"]); len(got) != 3 || got[0] != teamID || got[1] != user.Id || got[2] != group.Id {
		t.Fatalf("unexpected policies %v", got)
	}
	groupPolicy := body["policies"].([]any)[2].(map[string]any)["abilities"].(map[string]any)
	if groupPolicy["update"] != true || groupPolicy["delete"] != false {
		t.Fatalf("expected the group admin to update but not delete the group, got %v", groupPolicy)
	}
}

func TestAuthInfoAllowedDomains(t *testing.T) {
	e := setup(t, auth.Config{})
	b := e.browser()
	b.signIn(ada)
	user := onlyRecord(t, e.app, "users", nil)
	testutil.Save(t, e.app, "team_domains", map[string]any{"teamId": user.GetString("teamId"), "name": "acme.com", "createdById": user.Id})

	_, data := b.info()
	if domains, _ := data["team"].(map[string]any)["allowedDomains"].([]any); len(domains) != 1 || domains[0] != "acme.com" {
		t.Fatalf("unexpected allowed domains %v", data["team"])
	}
}

func TestAuthInfoCollaborationToken(t *testing.T) {
	e := setup(t, auth.Config{SecretKey: "test-secret"})
	b := e.browser()
	b.signIn(ada)

	// A session gets a collaboration token.
	if _, data := b.info(); data["collaborationToken"] == nil {
		t.Fatalf("expected a collaboration token, got %v", data)
	}

	// An API key does not.
	key := e.createKey(b.sessionToken(), `{"name":"CI key"}`)
	status, body := e.call(key, "/api/auth.info", "{}")
	data, _ := body["data"].(map[string]any)
	if status != http.StatusOK {
		t.Fatalf("auth.info with an API key: %d %v", status, body)
	}
	if _, ok := data["collaborationToken"]; ok {
		t.Fatalf("expected no collaboration token for an API key, got %v", data["collaborationToken"])
	}
}

func TestAuthInfoRequiresActiveTeam(t *testing.T) {
	e := setup(t, auth.Config{})
	b := e.browser()
	b.signIn(ada)
	team := onlyRecord(t, e.app, "teams", nil)
	team.Set("deletedAt", types.NowDateTime())
	if err := e.app.Save(team); err != nil {
		t.Fatal(err)
	}
	if status, _ := b.info(); status != http.StatusUnauthorized {
		t.Fatalf("expected 401 for a deleted workspace, got %d", status)
	}
}

func TestAuthInfoRequiresAuthentication(t *testing.T) {
	e := setup(t, auth.Config{})
	if status, _ := e.call("", "/api/auth.info", "{}"); status != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", status)
	}
}
