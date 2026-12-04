package integrations

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func TestSetPath(t *testing.T) {
	got := setPath(map[string]any{"linear": map[string]any{"workspace": map[string]any{"id": "1"}}, "other": true}, []string{"linear", "workspace", "logoUrl"}, "u")
	want := map[string]any{"linear": map[string]any{"workspace": map[string]any{"id": "1", "logoUrl": "u"}}, "other": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("setPath = %v", got)
	}
	if got := setPath(nil, []string{"figma", "account", "avatarUrl"}, "u"); !reflect.DeepEqual(got, map[string]any{"figma": map[string]any{"account": map[string]any{"avatarUrl": "u"}}}) {
		t.Errorf("setPath(nil) = %v", got)
	}
}

// Covers UploadIntegrationLogoTask.
func TestUploadLogo(t *testing.T) {
	const secretKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	admin := testutil.User(t, app, team, "admin@acme.test", "admin")
	remote := &testutil.FakeHTTP{}
	remote.Set("GET cdn.test/logo.png", 200, "\x89PNG\r\n\x1a\nfake image")
	remote.Set("GET cdn.test/page.html", 200, "<html></html>")
	storage := files.NewStorage(app, "")
	creator := files.NewCreator(app, files.Config{SecretKey: "secret", FetchClient: remote.Client()}, storage)

	authn, err := SaveAuthentication(app, secretKey, map[string]any{"service": "linear", "userId": admin.Id, "teamId": team.Id, "token": "token"})
	if err != nil {
		t.Fatal(err)
	}
	integration := testutil.Save(t, app, Collection, map[string]any{
		"service": "linear", "type": policy.IntegrationTypeEmbed, "teamId": team.Id, "userId": admin.Id, "authenticationId": authn.Id,
		"settings": map[string]any{"linear": map[string]any{"workspace": map[string]any{"id": "org", "logoUrl": "https://cdn.test/logo.png"}}},
	})
	path := []string{"linear", "workspace", "logoUrl"}

	// Not an image: nothing is stored.
	if err := uploadLogo(context.Background(), app, creator, secretKey, LogoProps{IntegrationID: integration.Id, LogoURL: "https://cdn.test/page.html", SettingsPath: path}); err != nil {
		t.Fatal(err)
	}
	if n := testutil.Count(t, app, "attachments"); n != 0 {
		t.Errorf("attachments for a page = %d", n)
	}

	// Older jobs without a settings path do nothing.
	if err := uploadLogo(context.Background(), app, creator, secretKey, LogoProps{IntegrationID: integration.Id, LogoURL: "https://cdn.test/logo.png"}); err != nil {
		t.Fatal(err)
	}
	if n := testutil.Count(t, app, "attachments"); n != 0 {
		t.Errorf("attachments without a path = %d", n)
	}

	if err := uploadLogo(context.Background(), app, creator, secretKey, LogoProps{IntegrationID: integration.Id, LogoURL: "https://cdn.test/logo.png", SettingsPath: path, TokenDomain: "test"}); err != nil {
		t.Fatal(err)
	}
	if req, _ := remote.Last("GET cdn.test/logo.png"); req.Header.Get("Authorization") != "Bearer token" {
		t.Errorf("download headers %v", req.Header)
	}
	attachments, err := app.FindAllRecords("attachments")
	if err != nil || len(attachments) != 1 {
		t.Fatalf("attachments %d %v", len(attachments), err)
	}
	a := attachments[0]
	if a.GetString("userId") != admin.Id || a.GetString("teamId") != team.Id || a.GetString("contentType") != "image/png" || a.GetString("acl") != "public-read" {
		t.Errorf("attachment %v", a.FieldsData())
	}
	fresh, err := app.FindRecordById(Collection, integration.Id)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]map[string]map[string]any
	_ = fresh.UnmarshalJSONField("settings", &s)
	if got := s["linear"]["workspace"]; got["logoUrl"] != files.AttachmentURL(a) || got["id"] != "org" {
		t.Errorf("settings %v", got)
	}
	if _, err := storage.Read(a.GetString("key")); err != nil {
		t.Errorf("stored file: %v", err)
	}

	// An integration removed during the download keeps no copy.
	remote.Handle("GET cdn.test/gone.png", func(*http.Request, string) testutil.FakeRoute {
		gone, err := app.FindRecordById(Collection, integration.Id)
		if err != nil {
			t.Error(err)
		} else {
			gone.Set("deletedAt", types.NowDateTime())
			if err := app.Save(gone); err != nil {
				t.Error(err)
			}
		}
		return testutil.FakeRoute{Status: 200, Body: "\x89PNG\r\n\x1a\nfake image"}
	})
	if err := uploadLogo(context.Background(), app, creator, secretKey, LogoProps{IntegrationID: integration.Id, LogoURL: "https://cdn.test/gone.png", SettingsPath: path}); err != nil {
		t.Fatal(err)
	}
	if n := remote.Sent("GET cdn.test/gone.png"); n != 1 {
		t.Errorf("downloads of the logo = %d", n)
	}
	if n := testutil.Count(t, app, "attachments"); n != 1 {
		t.Errorf("attachments after the integration went away = %d", n)
	}

	// A logo off the service's domain, or of a service without one such as
	// Figma's public avatars, is downloaded without the token, by an
	// integration that may have none.
	public := testutil.Save(t, app, Collection, map[string]any{
		"service": "figma", "type": policy.IntegrationTypeLinkedAccount, "teamId": team.Id, "userId": admin.Id,
	})
	for _, domain := range []string{"", "linear.app", "cdn.test.evil"} {
		sent := remote.Sent("GET cdn.test/logo.png")
		if err := uploadLogo(context.Background(), app, creator, secretKey, LogoProps{IntegrationID: public.Id, LogoURL: "https://cdn.test/logo.png", SettingsPath: []string{"figma", "account", "avatarUrl"}, TokenDomain: domain}); err != nil {
			t.Fatal(err)
		}

		// A download must happen: the integration has no token, so one
		// skipped for the token's sake would leave the earlier request last.
		if n := remote.Sent("GET cdn.test/logo.png"); n != sent+1 {
			t.Errorf("domain %q: downloads = %d, want %d", domain, n, sent+1)
		}
		if req, _ := remote.Last("GET cdn.test/logo.png"); req.Header.Get("Authorization") != "" {
			t.Errorf("domain %q: download headers %v", domain, req.Header)
		}
	}
	if fresh, err := app.FindRecordById(Collection, public.Id); err != nil || !strings.Contains(fresh.GetString("settings"), "avatarUrl") {
		t.Errorf("public logo settings %v %v", fresh, err)
	}

	// A Linear job queued before TokenDomain existed carries none, and still
	// sends the token, to Linear's domain only.
	remote.Set("GET public.linear.app/logo.png", 200, "\x89PNG\r\n\x1a\nfake image")
	queued := testutil.Save(t, app, Collection, map[string]any{
		"service": "linear", "type": policy.IntegrationTypeEmbed, "teamId": team.Id, "userId": admin.Id, "authenticationId": authn.Id,
	})
	for logoURL, want := range map[string]string{"https://public.linear.app/logo.png": "Bearer token", "https://cdn.test/logo.png": ""} {
		if err := uploadLogo(context.Background(), app, creator, secretKey, LogoProps{IntegrationID: queued.Id, LogoURL: logoURL, SettingsPath: path}); err != nil {
			t.Fatal(err)
		}
		if req, _ := remote.Last("GET " + strings.TrimPrefix(logoURL, "https://")); req.Header.Get("Authorization") != want {
			t.Errorf("queued job for %s: download headers %v", logoURL, req.Header)
		}
	}
}

func TestOnDomain(t *testing.T) {
	for _, tc := range []struct {
		url, domain string
		want        bool
	}{
		{"https://public.linear.app/logo.png", "linear.app", true},
		{"https://LINEAR.app/logo.png", "linear.app", true},
		{"https://public.linear.app/logo.png", "Linear.App", true},
		{"https://evillinear.app/logo.png", "linear.app", false},
		{"https://linear.app.evil.test/logo.png", "linear.app", false},
		{"http://public.linear.app/logo.png", "linear.app", false},
		{"https://public.linear.app/logo.png", "", false},
	} {
		if got := onDomain(tc.url, tc.domain); got != tc.want {
			t.Errorf("onDomain(%q, %q) = %v", tc.url, tc.domain, got)
		}
	}
}
