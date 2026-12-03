package auth_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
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
	call := func(userAgent string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/api/auth.info", strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+session)
		req.Header.Set("User-Agent", userAgent)
		res, err := http.DefaultClient.Do(req)
		status, data := decode(t, res, err)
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
}
