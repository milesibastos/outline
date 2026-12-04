package auth_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

const (
	chromeOnMac    = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36"
	safariOnIPhone = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1"
)

// From server/middlewares/userAgent.test.ts, through the client flag
// User.updateActiveAt sets from ctx.userAgent.
func TestUserAgentMiddleware(t *testing.T) {
	t.Run("should parse a desktop user agent", func(t *testing.T) {
		if got := auth.ClientFlag(chromeOnMac); got != auth.FlagDesktopWeb {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("should parse a mobile user agent", func(t *testing.T) {
		if got := auth.ClientFlag(safariOnIPhone); got != auth.FlagMobileWeb {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("should use a placeholder when the header is missing", func(t *testing.T) {
		if got := auth.ClientFlag(""); got != "" {
			t.Fatalf("got %q", got)
		}
	})
}

// Cases of express-useragent's isDesktop and isMobile that decide the flag.
func TestClientFlag(t *testing.T) {
	for ua, want := range map[string]string{
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Outline/0.84.0 Chrome/130.0.0.0 Electron/33.0.0 Safari/537.36": auth.FlagDesktop,
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36":                                      auth.FlagDesktopWeb,
		"Mozilla/5.0 (X11; Linux x86_64; rv:132.0) Gecko/20100101 Firefox/132.0":                                                                               auth.FlagDesktopWeb,
		"Mozilla/5.0 (X11; CrOS x86_64 14541.0.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36":                                       auth.FlagDesktopWeb,
		"Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Mobile Safari/537.36":                                auth.FlagMobileWeb,
		"Mozilla/5.0 (Linux; Android 13; SM-X700) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36":                                       auth.FlagMobileWeb,
		"Mozilla/5.0 (iPad; CPU OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Safari/604.1":                                     auth.FlagMobileWeb,
		"curl/8.5.0":     "",
		"Go-http-client": "",
		"unknown":        "",
	} {
		if got := auth.ClientFlag(ua); got != want {
			t.Errorf("%s: got %q, want %q", ua, got, want)
		}
	}
}

// Team.updateActiveAt and User.updateActiveAt, which the auth middleware
// runs on every authenticated request (server/middlewares/authentication.ts).
// Node has no test of its own for them; these follow ApiKey.test.ts.
func TestUpdateActiveAt(t *testing.T) {
	e := setup(t, auth.Config{SecretKey: "test-secret"})
	b := e.browser()
	b.signIn(ada)
	session := b.sessionToken()
	user := onlyRecord(t, e.app, "users", nil)
	team := onlyRecord(t, e.app, "teams", nil)

	setActive := func(r *core.Record, at time.Time) {
		t.Helper()
		v, _ := types.ParseDateTime(at)
		params := dbx.Params{"lastActiveAt": v.String(), "updatedAt": v.String()}
		if r.Collection().Name == "users" {
			params["lastActiveIp"] = ""
		}
		if _, err := e.app.DB().Update(r.Collection().Name, params, dbx.HashExp{"id": r.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	reload := func(r *core.Record) *core.Record {
		t.Helper()
		r, err := e.app.FindRecordById(r.Collection().Name, r.Id)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	request := func(token, userAgent string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/api/auth.info", strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("User-Agent", userAgent)
		res, err := http.DefaultClient.Do(req)
		return decode(t, res, err)
	}
	call := func(userAgent string) map[string]any {
		t.Helper()
		status, data := request(session, userAgent)
		if status != http.StatusOK {
			t.Fatalf("auth.info: %d %v", status, data)
		}
		return data
	}

	t.Run("should update lastActiveAt", func(t *testing.T) {
		old := time.Now().Add(-10 * time.Minute)
		setActive(user, old)
		setActive(team, old)

		data := call(chromeOnMac)
		u, tm := reload(user), reload(team)
		for _, r := range []*core.Record{u, tm} {
			if !r.GetDateTime("lastActiveAt").Time().After(old.Add(time.Minute)) {
				t.Fatalf("%s: lastActiveAt not refreshed: %v", r.Collection().Name, r.GetDateTime("lastActiveAt"))
			}
			if !r.GetDateTime("updatedAt").Time().After(old.Add(time.Minute)) {
				t.Fatalf("%s: updatedAt not bumped: %v", r.Collection().Name, r.GetDateTime("updatedAt"))
			}
		}
		if u.GetString("lastActiveIp") != "127.0.0.1" {
			t.Fatalf("lastActiveIp %q", u.GetString("lastActiveIp"))
		}
		var flags map[string]int
		_ = u.UnmarshalJSONField("flags", &flags)
		if flags[auth.FlagDesktopWeb] != 1 {
			t.Fatalf("flags %v", flags)
		}

		// The request sees the refreshed user, as Node mutates the instance.
		inner, _ := data["data"].(map[string]any)
		if got := field(inner, "user", "lastActiveAt"); got == "" || strings.HasPrefix(got, old.UTC().Format("2006-01-02T15:04")) {
			t.Fatalf("auth.info lastActiveAt %q", got)
		}
	})

	t.Run("should not update lastActiveAt within 5 minutes", func(t *testing.T) {
		recent := time.Now().Add(-2 * time.Minute)
		setActive(user, recent)
		setActive(team, recent)

		// The client is recorded already, so the request has nothing to write
		// even when this test runs alone.
		if _, err := e.app.DB().Update("users", dbx.Params{"flags": `{"` + auth.FlagDesktopWeb + `":1}`}, dbx.HashExp{"id": user.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
		before, beforeTeam := reload(user), reload(team)

		call(chromeOnMac)
		u, tm := reload(user), reload(team)
		if !u.GetDateTime("lastActiveAt").Equal(before.GetDateTime("lastActiveAt")) ||
			!tm.GetDateTime("lastActiveAt").Equal(beforeTeam.GetDateTime("lastActiveAt")) ||
			!u.GetDateTime("updatedAt").Equal(before.GetDateTime("updatedAt")) ||
			!tm.GetDateTime("updatedAt").Equal(beforeTeam.GetDateTime("updatedAt")) {
			t.Fatalf("expected no write: user %v/%v team %v/%v",
				before.GetDateTime("lastActiveAt"), u.GetDateTime("lastActiveAt"),
				beforeTeam.GetDateTime("lastActiveAt"), tm.GetDateTime("lastActiveAt"))
		}

		// A new client is still recorded within the interval.
		call(safariOnIPhone)
		u = reload(user)
		var flags map[string]int
		_ = u.UnmarshalJSONField("flags", &flags)
		if flags[auth.FlagMobileWeb] != 1 || flags[auth.FlagDesktopWeb] != 1 {
			t.Fatalf("flags %v", flags)
		}
		if !u.GetDateTime("lastActiveAt").Equal(before.GetDateTime("lastActiveAt")) {
			t.Fatal("a flag change must not refresh lastActiveAt")
		}
	})

	t.Run("should update lastActiveAt when unset", func(t *testing.T) {
		if _, err := e.app.DB().Update("teams", dbx.Params{"lastActiveAt": ""}, dbx.HashExp{"id": team.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
		call("unknown")
		if reload(team).GetDateTime("lastActiveAt").IsZero() {
			t.Fatal("expected lastActiveAt to be set")
		}
	})

	t.Run("should update lastActiveAt for an API key", func(t *testing.T) {
		key := e.createKey(session, `{"name":"Active"}`)
		old := time.Now().Add(-10 * time.Minute)
		setActive(user, old)
		setActive(team, old)

		if status, data := request(key, "curl/8.5.0"); status != http.StatusOK {
			t.Fatalf("auth.info with the key: %d %v", status, data)
		}
		for _, r := range []*core.Record{reload(user), reload(team)} {
			if !r.GetDateTime("lastActiveAt").Time().After(old.Add(time.Minute)) {
				t.Fatalf("%s: lastActiveAt not refreshed: %v", r.Collection().Name, r.GetDateTime("lastActiveAt"))
			}
		}
	})

	t.Run("should not update lastActiveAt of a suspended user", func(t *testing.T) {
		old := time.Now().Add(-10 * time.Minute)
		setActive(user, old)
		setActive(team, old)
		if _, err := e.app.DB().Update("users", dbx.Params{"suspendedAt": types.NowDateTime().String()}, dbx.HashExp{"id": user.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = e.app.DB().Update("users", dbx.Params{"suspendedAt": ""}, dbx.HashExp{"id": user.Id}).Execute()
		})

		if status, data := request(session, safariOnIPhone); status != http.StatusForbidden {
			t.Fatalf("auth.info while suspended: %d %v", status, data)
		}
		u, tm := reload(user), reload(team)
		for _, r := range []*core.Record{u, tm} {
			if r.GetDateTime("lastActiveAt").Time().After(old.Add(time.Minute)) {
				t.Fatalf("%s: lastActiveAt refreshed for a refused request", r.Collection().Name)
			}
		}
		if u.GetString("lastActiveIp") != "" {
			t.Fatalf("lastActiveIp %q", u.GetString("lastActiveIp"))
		}
	})
}

// Parallel requests that load the same stale user and workspace write
// lastActiveAt once, with the address of the request that wrote it, and
// leave columns changed since they were loaded alone.
func TestUpdateActiveAtConcurrent(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Parallel")
	user := testutil.User(t, app, team, "ada@example.com", "member")
	old := types.NowDateTime().Add(-10 * time.Minute)
	for _, c := range []string{"users", "teams"} {
		if _, err := app.DB().Update(c, dbx.Params{"lastActiveAt": old, "updatedAt": old}, dbx.HashExp{"deletedAt": ""}).Execute(); err != nil {
			t.Fatal(err)
		}
	}

	const n = 8
	users, teams := make([]*core.Record, n), make([]*core.Record, n)
	for i := range n {
		var err error
		if users[i], err = app.FindRecordById("users", user.Id); err != nil {
			t.Fatal(err)
		}
		if teams[i], err = app.FindRecordById("teams", team.Id); err != nil {
			t.Fatal(err)
		}
	}

	// Saved after the requests loaded the user, as a concurrent rename.
	if _, err := app.DB().Update("users", dbx.Params{"name": "Renamed"}, dbx.HashExp{"id": user.Id}).Execute(); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			req := httptest.NewRequest(http.MethodPost, "/api/auth.info", nil)
			req.RemoteAddr = fmt.Sprintf("10.0.0.%d:1234", i+1)
			req.Header.Set("User-Agent", chromeOnMac)
			re := &core.RequestEvent{App: app}
			re.Request, re.Response = req, httptest.NewRecorder()
			auth.TouchActive(re, users[i], teams[i])
		})
	}
	wg.Wait()

	stored, err := app.FindRecordById("users", user.Id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.GetString("name") != "Renamed" {
		t.Fatalf("name %q: a concurrent change was overwritten", stored.GetString("name"))
	}
	var flags map[string]int
	_ = stored.UnmarshalJSONField("flags", &flags)
	if flags[auth.FlagDesktopWeb] != 1 {
		t.Fatalf("flags %v", flags)
	}
	for _, copies := range [][]*core.Record{users, teams} {
		written := 0
		for i, r := range copies {
			if !r.GetDateTime("lastActiveAt").After(old) {
				continue
			}
			written++
			if r.Collection().Name == "users" && stored.GetString("lastActiveIp") != fmt.Sprintf("10.0.0.%d", i+1) {
				t.Fatalf("lastActiveIp %q, written by request %d", stored.GetString("lastActiveIp"), i+1)
			}
		}
		if written != 1 {
			t.Fatalf("%s: %d requests wrote lastActiveAt, want 1", copies[0].Collection().Name, written)
		}
	}
}

// A user deleted after a request loaded it is not written: the address that
// deleting the user cleared stays cleared.
func TestUpdateActiveAtDeletedUser(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Deleted")
	user := testutil.User(t, app, team, "ada@example.com", "member")
	loaded, err := app.FindRecordById("users", user.Id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB().Update("users", dbx.Params{"deletedAt": types.NowDateTime(), "lastActiveIp": ""}, dbx.HashExp{"id": user.Id}).Execute(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/auth.info", nil)
	req.Header.Set("User-Agent", safariOnIPhone)
	re := &core.RequestEvent{App: app}
	re.Request, re.Response = req, httptest.NewRecorder()
	auth.TouchActive(re, loaded, team)

	stored, err := app.FindRecordById("users", user.Id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.GetString("lastActiveIp") != "" || !stored.GetDateTime("lastActiveAt").IsZero() || stored.GetString("flags") != loaded.GetString("flags") {
		t.Fatalf("deleted user written: ip %q, lastActiveAt %v, flags %s",
			stored.GetString("lastActiveIp"), stored.GetDateTime("lastActiveAt"), stored.GetString("flags"))
	}
}
