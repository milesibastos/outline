package auth_test

import (
	"net/http"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
)

// The tests in this file port the #auth.info tests of
// server/routes/api/auth/auth.test.ts.

// save creates a record with the fields.
func (e *env) save(collection string, fields map[string]any) *core.Record {
	e.t.Helper()
	c, err := e.app.FindCollectionByNameOrId(collection)
	if err != nil {
		e.t.Fatal(err)
	}
	rec := core.NewRecord(c)
	rec.Load(fields)
	if err := e.app.Save(rec); err != nil {
		e.t.Fatal(err)
	}
	return rec
}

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
	team2 := e.save("teams", map[string]any{"name": "Beta"})
	e.save("users", map[string]any{"teamId": team2.Id, "email": "ada@acme.com", "name": "Ada", "role": "member", "jwtSecret": "s2"})
	team3 := e.save("teams", map[string]any{"name": "Gamma"})
	e.save("users", map[string]any{"teamId": team3.Id, "email": "grace@acme.com", "name": "Grace", "role": "member", "jwtSecret": "s3"})
	team4 := e.save("teams", map[string]any{"name": "Delta"})
	e.save("users", map[string]any{"teamId": team4.Id, "email": "ada@acme.com", "name": "Ada", "role": "member", "jwtSecret": "s4", "deletedAt": types.NowDateTime()})

	// Ada is in one group of her workspace; a deleted group and a group of
	// another workspace are left out.
	group := e.save("groups", map[string]any{"teamId": teamID, "name": "Engineering", "createdById": user.Id})
	e.save("group_users", map[string]any{"groupId": group.Id, "userId": user.Id, "permission": "admin", "createdById": user.Id})
	deleted := e.save("groups", map[string]any{"teamId": teamID, "name": "Old", "createdById": user.Id, "deletedAt": types.NowDateTime()})
	e.save("group_users", map[string]any{"groupId": deleted.Id, "userId": user.Id, "permission": "member", "createdById": user.Id})

	status, body := b.post("/api/auth.info")
	if status != http.StatusOK {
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

	if got := ids(data["availableTeams"]); len(got) != 2 || got[0] != teamID || got[1] != team2.Id {
		t.Fatalf("unexpected available teams %v", got)
	}
	signedIn := map[string]any{}
	for _, item := range data["availableTeams"].([]any) {
		m := item.(map[string]any)
		signedIn[m["id"].(string)] = m["isSignedIn"]
	}
	if signedIn[teamID] != true || signedIn[team2.Id] != false {
		t.Fatalf("unexpected isSignedIn %v", signedIn)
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
	if groupPolicy["update"] != true {
		t.Fatalf("expected the group admin to update the group, got %v", groupPolicy)
	}
}

func TestAuthInfoAllowedDomains(t *testing.T) {
	e := setup(t, auth.Config{})
	b := e.browser()
	b.signIn(ada)
	user := onlyRecord(t, e.app, "users", nil)
	e.save("team_domains", map[string]any{"teamId": user.GetString("teamId"), "name": "acme.com", "createdById": user.Id})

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
	if _, data := b.info(); data["collaborationToken"] == nil || data["collaborationToken"] == "" {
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
	team, err := e.app.FindRecordById("teams", onlyRecord(t, e.app, "users", nil).GetString("teamId"))
	if err != nil {
		t.Fatal(err)
	}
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
