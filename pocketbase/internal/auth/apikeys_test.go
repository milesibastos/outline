package auth_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
)

// call posts body to an API route with the bearer token, or with no
// Authorization header when token is empty.
func (e *env) call(token, path, body string) (int, map[string]any) {
	e.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	data := map[string]any{}
	_ = json.Unmarshal(raw, &data)
	return res.StatusCode, data
}

// sessionToken returns the browser's session cookie, to send as a bearer
// token.
func (b *browser) sessionToken() string {
	u, _ := url.Parse(b.env.srv.URL)
	for _, c := range b.Jar.Cookies(u) {
		if c.Name == auth.SessionCookie {
			return c.Value
		}
	}
	b.env.t.Fatal("no session")
	return ""
}

// createKey makes an API key with the session token and returns its value.
func (e *env) createKey(session, body string) string {
	e.t.Helper()
	status, data := e.call(session, "/api/apiKeys.create", body)
	if status != http.StatusOK {
		e.t.Fatalf("apiKeys.create: %d %v", status, data)
	}
	value := field(data, "data", "value")
	if !strings.HasPrefix(value, "ol_api_") || len(value) != len("ol_api_")+38 {
		e.t.Fatalf("unexpected key %q", value)
	}
	return value
}

func TestAPIKeys(t *testing.T) {
	e := setup(t, auth.Config{})
	b := e.browser()
	b.signIn(ada)
	session := b.sessionToken()

	key := e.createKey(session, `{"name":"CI key"}`)
	stored := onlyRecord(t, e.app, "apiKeys", nil)
	if stored.GetString("hash") == "" || stored.GetString("secret") != "" || stored.GetString("last4") != key[len(key)-4:] {
		t.Fatalf("expected only the hash to be stored, got %v", stored.PublicExport())
	}

	// The key authenticates as Ada.
	status, data := e.call(key, "/api/auth.info", "{}")
	if inner, _ := data["data"].(map[string]any); status != http.StatusOK || field(inner, "user", "email") != "ada@acme.com" {
		t.Fatalf("expected Ada, got %d %v", status, data)
	}
	if stored, _ = e.app.FindRecordById("apiKeys", stored.Id); stored.GetDateTime("lastActiveAt").IsZero() {
		t.Fatal("expected lastActiveAt to be set")
	}

	// Never in the cookie.
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/api/auth.info", strings.NewReader("{}"))
	req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: key})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected a key in the cookie to be refused, got %d", res.StatusCode)
	}

	// A key cannot make keys or sign out.
	for _, path := range []string{"/api/apiKeys.create", "/api/auth.delete"} {
		if status, data := e.call(key, path, `{"name":"Other"}`); status != http.StatusForbidden || data["error"] != "authorization_error" {
			t.Fatalf("%s: expected an authorization error, got %d %v", path, status, data)
		}
	}

	// Scopes.
	for scope, allowed := range map[string]bool{
		`["auth.info"]`:      true,
		`["/api/auth.*"]`:    true,
		`["read"]`:           true,
		`["auth:read"]`:      true,
		`["write"]`:          true,
		`["documents:read"]`: false,
		`["create"]`:         false,
		`["documents.info"]`: false,
		`[]`:                 false,
		`["/api/*.*"]`:       true,
	} {
		scoped := e.createKey(session, `{"name":"Scoped","scope":`+scope+`}`)
		status, _ := e.call(scoped, "/api/auth.info", "{}")
		if allowed && status != http.StatusOK || !allowed && status != http.StatusForbidden {
			t.Fatalf("scope %s: unexpected status %d", scope, status)
		}
	}
	if status, _ := e.call(session, "/api/apiKeys.create", `{"name":"Bad","scope":["nope:nope"]}`); status != http.StatusBadRequest {
		t.Fatalf("expected an invalid scope to be refused, got %d", status)
	}

	// Expired keys are refused.
	expired := e.createKey(session, `{"name":"Old","expiresAt":"2020-01-01T00:00:00.000Z"}`)
	if status, data := e.call(expired, "/api/auth.info", "{}"); status != http.StatusUnauthorized || data["message"] != "API key is expired" {
		t.Fatalf("expected an expired key to be refused, got %d %v", status, data)
	}

	// Deleted keys are refused.
	status, data = e.call(session, "/api/apiKeys.delete", `{"id":"`+stored.Id+`"}`)
	if status != http.StatusOK {
		t.Fatalf("apiKeys.delete: %d %v", status, data)
	}
	if status, _ := e.call(key, "/api/auth.info", "{}"); status != http.StatusUnauthorized {
		t.Fatalf("expected a deleted key to be refused, got %d", status)
	}
}

func TestLegacyAPIKey(t *testing.T) {
	e := setup(t, auth.Config{})
	e.browser().signIn(ada)
	user := onlyRecord(t, e.app, "users", nil)

	// Keys made before hashing were stored as is, without the prefix.
	legacy := strings.Repeat("a", 38)
	c, _ := e.app.FindCollectionByNameOrId("apiKeys")
	r := core.NewRecord(c)
	r.Load(map[string]any{"name": "Legacy", "userId": user.Id, "secret": legacy})
	if err := e.app.Save(r); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.call(legacy, "/api/auth.info", "{}"); status != http.StatusOK {
		t.Fatalf("expected a legacy key to work, got %d", status)
	}
}

func TestAPIKeysList(t *testing.T) {
	e := setup(t, auth.Config{})
	ab := e.browser()
	ab.signIn(ada)
	bb := e.browser()
	bb.signIn(identity{Sub: "bob-1", Email: "bob@acme.com", EmailVerified: true, Name: "Bob"})
	adaSession, bobSession := ab.sessionToken(), bb.sessionToken()

	e.createKey(adaSession, `{"name":"Ada one"}`)
	e.createKey(adaSession, `{"name":"Ada two"}`)
	bobKey := e.createKey(bobSession, `{"name":"Bob one"}`)

	names := func(data map[string]any) []string {
		var out []string
		list, _ := data["data"].([]any)
		for _, item := range list {
			out = append(out, item.(map[string]any)["name"].(string))
		}
		return out
	}

	// Everyone sees their own keys, newest first.
	if _, data := e.call(adaSession, "/api/apiKeys.list", "{}"); strings.Join(names(data), ",") != "Ada two,Ada one" {
		t.Fatalf("unexpected keys for Ada: %v", names(data))
	}
	if _, data := e.call(adaSession, "/api/apiKeys.list", `{"query":"one","direction":"ASC"}`); strings.Join(names(data), ",") != "Ada one" {
		t.Fatalf("unexpected search result: %v", names(data))
	}

	// An admin can list a member's keys; a member cannot list an admin's.
	bob, err := e.app.FindFirstRecordByData("users", "email", "bob@acme.com")
	if err != nil {
		t.Fatal(err)
	}
	ada, err := e.app.FindFirstRecordByData("users", "email", "ada@acme.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, data := e.call(adaSession, "/api/apiKeys.list", `{"userId":"`+bob.Id+`"}`); strings.Join(names(data), ",") != "Bob one" {
		t.Fatalf("unexpected keys for Bob: %v", names(data))
	}
	if status, _ := e.call(bobSession, "/api/apiKeys.list", `{"userId":"`+ada.Id+`"}`); status != http.StatusForbidden {
		t.Fatalf("expected a member to be refused another's keys, got %d", status)
	}

	// A member cannot delete an admin's key, an admin can delete a member's.
	adaKey := onlyRecord(t, e.app, "apiKeys", dbx.HashExp{"name": "Ada one"})
	if status, _ := e.call(bobSession, "/api/apiKeys.delete", `{"id":"`+adaKey.Id+`"}`); status != http.StatusForbidden {
		t.Fatalf("expected Bob to be refused, got %d", status)
	}
	bobRecord := onlyRecord(t, e.app, "apiKeys", dbx.HashExp{"name": "Bob one"})
	if status, _ := e.call(adaSession, "/api/apiKeys.delete", `{"id":"`+bobRecord.Id+`"}`); status != http.StatusOK {
		t.Fatalf("expected Ada to delete Bob's key, got %d", status)
	}
	if status, _ := e.call(bobKey, "/api/auth.info", "{}"); status != http.StatusUnauthorized {
		t.Fatalf("expected Bob's deleted key to be refused, got %d", status)
	}

	// Members may not make keys when the workspace turns it off.
	team := onlyRecord(t, e.app, "teams", nil)
	team.Set("preferences", map[string]any{"membersCanCreateApiKey": false})
	if err := e.app.Save(team); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.call(bobSession, "/api/apiKeys.create", `{"name":"Nope"}`); status != http.StatusForbidden {
		t.Fatalf("expected Bob to be refused, got %d", status)
	}
	e.createKey(adaSession, `{"name":"Admins still can"}`)
}
