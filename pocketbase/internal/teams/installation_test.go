package teams_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/milesibastos/outline/pocketbase/internal/teams"
)

// Ported from server/routes/api/installation/installation.test.ts.

func TestInstallationCreate(t *testing.T) {
	f := setup(t, false)
	form := func(teamName, userName, userEmail string) *httptest.ResponseRecorder {
		body := url.Values{"teamName": {teamName}, "userName": {userName}, "userEmail": {userEmail}}.Encode()
		req := httptest.NewRequest(http.MethodPost, "/api/installation.create", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}

	// should validate required fields
	if rec := form("", "", "invalid-email"); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
	if rec := form("Initech", "Peter", "invalid-email"); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for the email, got %d", rec.Code)
	}

	// should fail when teams already exist
	rec := form("Initech", "Peter", "peter@initech.test")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Installation already has existing teams") {
		t.Fatalf("expected the installation to be refused, got %d %s", rec.Code, rec.Body)
	}

	// should create a team when no teams exist, and sign its admin in
	f.team.Set("deletedAt", "2026-01-01 00:00:00.000Z")
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	rec = form("Initech", "Peter", "peter@initech.test")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") == "" ||
		!strings.Contains(strings.Join(rec.Header().Values("Set-Cookie"), ";"), "accessToken=") {
		t.Fatalf("expected a signed-in redirect, got %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	team, err := f.app.FindFirstRecordByFilter("teams", "name = 'Initech'")
	if err != nil || team.GetString("subdomain") != "initech" || !team.GetBool("guestSignin") {
		t.Fatalf("unexpected team %v %v", team, err)
	}
	user, err := f.app.FindFirstRecordByFilter("users", "teamId = {:id}", dbx.Params{"id": team.Id})
	if err != nil || user.GetString("role") != "admin" || user.GetString("email") != "peter@initech.test" || user.GetString("accountId") == "" {
		t.Fatalf("unexpected admin %v %v", user, err)
	}
}

func TestInstallationCreateIsSelfHostedOnly(t *testing.T) {
	f := setup(t, true)
	if rec := f.anonymous("/api/installation.create", map[string]any{}); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
	f.as(t, f.admin).Post("/api/installation.info", nil).Expect(t, http.StatusNotFound)
}

func TestInstallationInfo(t *testing.T) {
	f := setup(t, false)

	// should require authentication
	if rec := f.anonymous("/api/installation.info", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	// should return installation information, from Docker Hub's tags
	// across pages.
	var hub *httptest.Server
	hub = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := map[string]any{"results": []map[string]string{{"name": "latest"}, {"name": "1.15.0"}, {"name": "1.14.1"}}, "next": hub.URL + "/page2"}
		if r.URL.Path == "/page2" {
			page = map[string]any{"results": []map[string]string{{"name": "1.14.0-beta"}, {"name": teams.Version}}}
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	defer hub.Close()
	defer teams.SetDockerHubTags(hub.URL + "/page1")()

	res := f.as(t, f.member).Post("/api/installation.info", nil).Expect(t, http.StatusOK)
	data := res.Data()
	if data["version"] != teams.Version || data["latestVersion"] != "1.15.0" || data["versionsBehind"] != float64(2) || res.JSON["policies"] == nil {
		t.Fatalf("unexpected info %v", res.JSON)
	}

	// Without Docker Hub, or with an answer that is not JSON, the version is
	// unknown. The subtests are named after the cases of
	// getInstallationInfo.test.ts.
	notJSON := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("Not JSON"))
	}))
	defer notJSON.Close()
	for _, c := range []struct{ name, tags string }{
		{"should return fallback values when Docker Hub is unreachable", "http://127.0.0.1:1/tags"},
		{"should return fallback values when response is not JSON", notJSON.URL},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer teams.SetDockerHubTags(c.tags)()
			data := f.as(t, f.member).Post("/api/installation.info", nil).Expect(t, http.StatusOK).Data()
			if data["latestVersion"] != teams.Version || data["versionsBehind"] != float64(-1) {
				t.Fatalf("unexpected fallback %v", data)
			}
		})
	}
}

// Version must follow the release in package.json, which upstream syncs
// change.
func TestVersionMatchesPackageJSON(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "package.json"))
	if err != nil {
		t.Skip("package.json not found:", err)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		t.Fatal(err)
	}
	if pkg.Version != teams.Version {
		t.Fatalf("teams.Version is %s, package.json has %s", teams.Version, pkg.Version)
	}
}
