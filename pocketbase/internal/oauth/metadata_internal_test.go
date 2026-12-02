package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// These tests mirror server/utils/oauth/ClientMetadataHelper.test.ts and
// server/queues/tasks/UploadOAuthClientLogoTask.test.ts.

type cimdFixture struct {
	h    *handlers
	app  core.App
	web  *testutil.Web
	jobs *testutil.Jobs
	team *core.Record
}

func newCIMDFixture(t *testing.T, cfg Config) *cimdFixture {
	t.Helper()
	app := testutil.App(t)
	f := &cimdFixture{app: app, web: &testutil.Web{}, jobs: &testutil.Jobs{}}
	cfg.HTTPClient = f.web.Client()
	cfg.Storage = files.NewStorage(app, "outline")
	deps := service.Deps{Auth: auth.Config{URL: "https://app.outline.dev"}, Jobs: f.jobs}
	Register(app, deps, cfg, nil)
	f.h = &handlers{deps: deps, cfg: cfg.withDefaults()}
	f.team = testutil.Team(t, app, "Acme")
	return f
}

func buildClientID() string {
	return "https://" + uuid.NewString() + ".example.com/oauth/client.json"
}

func buildDocument(clientID string, overrides map[string]any) map[string]any {
	doc := map[string]any{
		"client_id":                  clientID,
		"client_name":                "Example MCP Client",
		"client_uri":                 "https://example.com",
		"logo_uri":                   "https://example.com/logo.png",
		"redirect_uris":              []string{"https://example.com/callback"},
		"token_endpoint_auth_method": "none",
	}
	for k, v := range overrides {
		if v == nil {
			delete(doc, k)
		} else {
			doc[k] = v
		}
	}
	return doc
}

// serve answers clientID with body, as JSON unless it is a string.
func (f *cimdFixture) serve(t *testing.T, clientID string, body any, status int, header map[string]string) {
	t.Helper()
	text, ok := body.(string)
	if !ok {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		text = string(raw)
	}
	h := map[string]string{"Content-Type": "application/json"}
	maps.Copy(h, header)
	f.web.Handle(clientID, testutil.WebResponse{Status: status, Header: h, Body: text})
}

func (f *cimdFixture) find(clientID string) (*Client, error) {
	return f.h.findOrFetchClient(context.Background(), f.app, clientID, policy.NewActor(nil, f.team))
}

// cached is buildMetadataDocumentOAuthClient: a fresh cached metadata
// document client, with the fields overridden.
func (f *cimdFixture) cached(t *testing.T, fields map[string]any) *Client {
	t.Helper()
	data := map[string]any{
		"clientId": buildClientID(), "name": "Cached Client", "clientType": ClientPublic,
		"redirectUris": []string{"https://example.com/callback"}, "metadataExpiresAt": time.Now().Add(time.Hour),
	}
	for k, v := range fields {
		data[k] = v
	}
	c, _, err := NewClient(f.app, "", data)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.app.Save(c.Record); err != nil {
		t.Fatal(err)
	}
	return &c
}

func expectInvalidMetadata(t *testing.T, err error, message string) {
	t.Helper()
	var ae *api.Error
	if !errors.As(err, &ae) || ae.ID != "invalid_client_metadata" || ae.Status != http.StatusUnprocessableEntity {
		t.Fatalf("expected invalid_client_metadata, got %v", err)
	}
	if !strings.Contains(ae.Message, message) {
		t.Fatalf("message %q does not contain %q", ae.Message, message)
	}
}

func TestIsValidClientIDURL(t *testing.T) {
	for _, tc := range []struct {
		name string
		ids  []string
		want bool
	}{
		{"an https URL with a path", []string{"https://claude.ai/oauth/mcp-oauth-client-metadata"}, true},
		{"a query string", []string{"https://example.com/client.json?version=1"}, true},
		{"http", []string{"http://example.com/client"}, false},
		{"a URL without a path", []string{"https://example.com", "https://example.com?client=1"}, false},
		{"a root path", []string{"https://example.com/"}, true},
		{"a fragment", []string{"https://example.com/client#a"}, false},
		{"userinfo", []string{"https://user:pass@example.com/client", "https://user@example.com/client"}, false},
		{"empty userinfo", []string{"https://@example.com/client", "https://:@example.com/client"}, false},
		{"dot path segments", []string{"https://example.com/a/../client", "https://example.com/./client", "https://example.com/a/%2E%2E/client"}, false},
		{"backslashes and whitespace that hide dot segments", []string{"https://example.com/a\\../client", "https://example.com/a/.\t./client", "https://example.com/a/.\n./client"}, false},
		{"a hostname with a trailing dot", []string{"https://example.com./client"}, false},
		{"a value that is not a URL", []string{"https://", "abc123"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, id := range tc.ids {
				if got := IsValidClientIDURL(id); got != tc.want {
					t.Errorf("IsValidClientIDURL(%q) = %v", id, got)
				}
			}
		})
	}
}

func TestIsInstallationHost(t *testing.T) {
	f := newCIMDFixture(t, Config{})
	expect := func(t *testing.T, host string, want bool) {
		t.Helper()
		got, err := f.h.isInstallationHost(f.app, host)
		if err != nil || got != want {
			t.Fatalf("isInstallationHost(%q) = %v, %v", host, got, err)
		}
	}

	t.Run("the base domain and its subdomains", func(t *testing.T) {
		expect(t, "outline.dev", true)
		expect(t, "team.outline.dev", true)
	})
	t.Run("a custom workspace domain", func(t *testing.T) {
		domain := uuid.NewString() + ".example.org"
		testutil.Save(t, f.app, "teams", map[string]any{"name": "Custom", "domain": domain})
		expect(t, domain, true)
	})
	t.Run("a custom share domain", func(t *testing.T) {
		domain := uuid.NewString() + ".example.org"
		user := testutil.User(t, f.app, f.team, uuid.NewString()+"@acme.test", "admin")
		testutil.Save(t, f.app, "shares", map[string]any{"teamId": f.team.Id, "userId": user.Id, "domain": domain})
		expect(t, domain, true)
	})
	t.Run("a hostname with a trailing dot", func(t *testing.T) {
		expect(t, "app.outline.dev.", true)
	})
	t.Run("file storage", func(t *testing.T) {
		g := newCIMDFixture(t, Config{StorageURLs: []string{"", "https://cdn.example.net/assets"}})
		if got, _ := g.h.isInstallationHost(g.app, "cdn.example.net"); !got {
			t.Fatal("the CDN host is not an installation host")
		}
	})
	t.Run("another host", func(t *testing.T) {
		expect(t, "claude.ai", false)
		expect(t, "notoutline.dev", false)
	})
}

func TestCacheExpiry(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	httpDate := func(at time.Time) string { return at.UTC().Format(http.TimeFormat) }
	expect := func(t *testing.T, header map[string]string, want time.Duration) {
		t.Helper()
		h := http.Header{}
		for k, v := range header {
			h.Set(k, v)
		}
		if got := cacheExpiry(h, now).Sub(now); got != want {
			t.Fatalf("cacheExpiry(%v) = now + %v, want now + %v", header, got, want)
		}
	}

	t.Run("max-age", func(t *testing.T) {
		expect(t, map[string]string{"Cache-Control": "public, max-age=3600"}, time.Hour)
	})
	t.Run("Expires when there is no max-age", func(t *testing.T) {
		expect(t, map[string]string{"Expires": httpDate(now.Add(2 * time.Hour))}, 2*time.Hour)
	})
	t.Run("subtracts the Age of the response", func(t *testing.T) {
		expect(t, map[string]string{"Cache-Control": "max-age=7200", "Age": "3600"}, time.Hour)
	})
	t.Run("not past Expires when the Date header is old", func(t *testing.T) {
		date := now.Add(-30 * time.Minute)
		expect(t, map[string]string{"Date": httpDate(date), "Expires": httpDate(date.Add(90 * time.Minute))}, time.Hour)
	})
	t.Run("the time since the Date header is age for max-age", func(t *testing.T) {
		expect(t, map[string]string{"Cache-Control": "max-age=5400", "Date": httpDate(now.Add(-30 * time.Minute))}, time.Hour)
	})
	t.Run("the Age header when it is larger than the time since Date", func(t *testing.T) {
		expect(t, map[string]string{"Cache-Control": "max-age=7200", "Age": "3600", "Date": httpDate(now)}, time.Hour)
	})
	for _, cc := range []string{"no-store", "no-cache", "no-cache, max-age=86400"} {
		t.Run("expires at once for "+cc, func(t *testing.T) {
			expect(t, map[string]string{"Cache-Control": cc}, 0)
		})
	}
	t.Run("clamps to the minimum duration", func(t *testing.T) {
		expect(t, map[string]string{"Cache-Control": "max-age=0"}, minMetadataCacheDuration)
	})
	t.Run("clamps to the maximum duration", func(t *testing.T) {
		expect(t, map[string]string{"Cache-Control": "max-age=31536000"}, 24*time.Hour)
	})
}

func TestFindOrFetchClient(t *testing.T) {
	t.Run("not when the team has turned MCP off", func(t *testing.T) {
		f := newCIMDFixture(t, Config{})
		id := buildClientID()
		f.serve(t, id, buildDocument(id, nil), 200, nil)
		f.team.Set("preferences", map[string]any{"mcp": false})
		if err := f.app.Save(f.team); err != nil {
			t.Fatal(err)
		}
		if _, err := f.find(id); err == nil || f.web.Requests(id) != 0 {
			t.Fatalf("err = %v, requests = %d", err, f.web.Requests(id))
		}
	})

	t.Run("not when metadata documents are disabled", func(t *testing.T) {
		f := newCIMDFixture(t, Config{DisableCIMD: true})
		id := buildClientID()
		f.serve(t, id, buildDocument(id, nil), 200, nil)
		if c, err := f.find(id); c != nil || err != nil || f.web.Requests(id) != 0 {
			t.Fatalf("client = %v, err = %v, requests = %d", c, err, f.web.Requests(id))
		}
	})

	f := newCIMDFixture(t, Config{})

	t.Run("a generated client without fetching", func(t *testing.T) {
		creator := testutil.User(t, f.app, f.team, uuid.NewString()+"@acme.test", "admin")
		c, _, err := NewClient(f.app, strings.Repeat("0123456789abcdef", 4), map[string]any{
			"name": "App", "teamId": f.team.Id, "createdById": creator.Id, "clientType": ClientConfidential,
			"redirectUris": []string{"https://example.com/callback"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.app.Save(c.Record); err != nil {
			t.Fatal(err)
		}
		found, err := f.find(c.ClientID())
		if err != nil || found == nil || found.Id != c.Id {
			t.Fatalf("found %v, %v", found, err)
		}
	})

	t.Run("fetches and stores a new client", func(t *testing.T) {
		id := buildClientID()
		f.serve(t, id, buildDocument(id, nil), 200, map[string]string{"Cache-Control": "max-age=3600"})
		c, err := f.find(id)
		if err != nil {
			t.Fatal(err)
		}
		if c.ClientID() != id || c.GetString("name") != "Example MCP Client" ||
			strings.Join(c.RedirectURIs(), ",") != "https://example.com/callback" ||
			c.GetString("developerUrl") != "https://example.com" || c.GetString("avatarUrl") != "" ||
			c.GetString("clientType") != ClientPublic || c.GetBool("published") ||
			c.GetString("teamId") != "" || c.GetString("createdById") != "" ||
			!c.IsCIMD() || c.IsDCR() || c.GetString("clientSecret") != "" || c.GetString("registrationAccessTokenHash") != "" {
			t.Fatalf("unexpected client %v", c.FieldsData())
		}
		if !c.GetDateTime("metadataExpiresAt").Time().After(time.Now().Add(59 * time.Minute)) {
			t.Fatalf("expires at %v", c.GetDateTime("metadataExpiresAt"))
		}
	})

	t.Run("a fresh cached client without fetching", func(t *testing.T) {
		cached := f.cached(t, nil)
		f.serve(t, cached.ClientID(), buildDocument(cached.ClientID(), nil), 200, nil)
		c, err := f.find(cached.ClientID())
		if err != nil || c.Id != cached.Id || f.web.Requests(cached.ClientID()) != 0 {
			t.Fatalf("client = %v, err = %v, requests = %d", c, err, f.web.Requests(cached.ClientID()))
		}
	})

	t.Run("fetches again when the cached client has expired", func(t *testing.T) {
		cached := f.cached(t, map[string]any{"metadataExpiresAt": time.Now().Add(-time.Second)})
		id := cached.ClientID()
		f.serve(t, id, buildDocument(id, map[string]any{"client_name": "Renamed Client"}), 200, nil)
		c, err := f.find(id)
		if err != nil || f.web.Requests(id) != 1 || c.Id != cached.Id || c.GetString("name") != "Renamed Client" ||
			!c.GetDateTime("metadataExpiresAt").Time().After(time.Now()) {
			t.Fatalf("client = %v, err = %v, requests = %d", c, err, f.web.Requests(id))
		}
	})

	t.Run("fetches a no-cache document again on the next request", func(t *testing.T) {
		id := buildClientID()
		f.serve(t, id, buildDocument(id, nil), 200, map[string]string{"Cache-Control": "no-cache, max-age=86400"})
		first, err := f.find(id)
		if err != nil {
			t.Fatal(err)
		}
		second, err := f.find(id)
		if err != nil || second.Id != first.Id || f.web.Requests(id) != 2 {
			t.Fatalf("second = %v, err = %v, requests = %d", second, err, f.web.Requests(id))
		}
	})

	t.Run("uploads the logo in the background", func(t *testing.T) {
		id := buildClientID()
		f.serve(t, id, buildDocument(id, nil), 200, nil)
		c, err := f.find(id)
		if err != nil {
			t.Fatal(err)
		}
		want := logoProps{OAuthClientID: c.Id, LogoURL: "https://example.com/logo.png"}
		jobs := f.jobs.Named(UploadLogoTask)
		if len(jobs) == 0 || jobs[len(jobs)-1] != want {
			t.Fatalf("jobs = %v", jobs)
		}
	})

	t.Run("keeps the stored logo when the document still has one", func(t *testing.T) {
		cached := f.cached(t, map[string]any{
			"avatarUrl":         "/api/files.get?key=public/oauth-clients/abc/logo.png",
			"metadataExpiresAt": time.Now().Add(-time.Second),
		})
		f.serve(t, cached.ClientID(), buildDocument(cached.ClientID(), nil), 200, nil)
		c, err := f.find(cached.ClientID())
		if err != nil || c.GetString("avatarUrl") != cached.GetString("avatarUrl") {
			t.Fatalf("client = %v, err = %v", c, err)
		}
	})

	t.Run("removes the logo when the document no longer has one", func(t *testing.T) {
		cached := f.cached(t, map[string]any{
			"avatarUrl":         "/api/files.get?key=public/oauth-clients/abc/logo.png",
			"metadataExpiresAt": time.Now().Add(-time.Second),
		})
		f.serve(t, cached.ClientID(), buildDocument(cached.ClientID(), map[string]any{"logo_uri": nil}), 200, nil)
		c, err := f.find(cached.ClientID())
		if err != nil || c.GetString("avatarUrl") != "" {
			t.Fatalf("client = %v, err = %v", c, err)
		}
	})

	t.Run("keeps the cached client when a new fetch fails", func(t *testing.T) {
		cached := f.cached(t, map[string]any{"metadataExpiresAt": time.Now().Add(-time.Second)})
		cached, _ = FindClient(f.app, cached.Id)
		f.serve(t, cached.ClientID(), "error", 500, nil)
		_, err := f.find(cached.ClientID())
		expectInvalidMetadata(t, err, "status 500")
		reloaded, _ := FindClient(f.app, cached.Id)
		if reloaded.GetString("name") != cached.GetString("name") ||
			!reloaded.GetDateTime("metadataExpiresAt").Equal(cached.GetDateTime("metadataExpiresAt")) {
			t.Fatalf("the cached client changed: %v", reloaded.FieldsData())
		}
	})

	t.Run("creates one client for concurrent first fetches", func(t *testing.T) {
		id := buildClientID()
		f.serve(t, id, buildDocument(id, nil), 200, nil)
		var wg sync.WaitGroup
		errs := make([]error, 3)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, err := f.find(id)
				if err == nil && c == nil {
					err = errors.New("no client")
				}
				errs[i] = err
			}()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
		if n, _ := f.app.CountRecords(ClientsCollection, dbx.HashExp{"clientId": id}); n != 1 {
			t.Fatalf("%d clients", n)
		}
	})

	t.Run("not an invalid client_id URL", func(t *testing.T) {
		if c, err := f.find("https://example.com/a/../client"); c != nil || err != nil {
			t.Fatalf("client = %v, err = %v", c, err)
		}
	})

	for _, status := range []int{404, 201} {
		t.Run("rejects status "+http.StatusText(status), func(t *testing.T) {
			id := buildClientID()
			f.serve(t, id, buildDocument(id, nil), status, nil)
			_, err := f.find(id)
			expectInvalidMetadata(t, err, "")
		})
	}

	t.Run("does not follow redirects", func(t *testing.T) {
		id, target := buildClientID(), buildClientID()
		f.serve(t, target, buildDocument(id, nil), 200, nil)
		f.web.Handle(id, testutil.WebResponse{Status: 302, Header: map[string]string{"Location": target}})
		_, err := f.find(id)
		expectInvalidMetadata(t, err, "status 302")
		if f.web.Requests(target) != 0 {
			t.Fatal("followed the redirect")
		}
	})

	t.Run("rejects a document larger than the limit", func(t *testing.T) {
		id := buildClientID()
		f.serve(t, id, buildDocument(id, map[string]any{"padding": strings.Repeat("x", maxMetadataDocumentSize)}), 200, nil)
		_, err := f.find(id)
		expectInvalidMetadata(t, err, "could not be fetched")
	})

	invalid := func(name string, overrides map[string]any, message string) {
		t.Run(name, func(t *testing.T) {
			id := buildClientID()
			f.serve(t, id, buildDocument(id, overrides), 200, nil)
			_, err := f.find(id)
			expectInvalidMetadata(t, err, message)
			if c, _ := FindClientByClientID(f.app, id); c != nil {
				t.Fatal("the invalid client was stored")
			}
		})
	}
	valid := func(name string, overrides map[string]any, check func(*Client) bool) {
		t.Run(name, func(t *testing.T) {
			id := buildClientID()
			f.serve(t, id, buildDocument(id, overrides), 200, nil)
			c, err := f.find(id)
			if err != nil || c == nil || (check != nil && !check(c)) {
				t.Fatalf("client = %v, err = %v", c, err)
			}
		})
	}

	t.Run("rejects invalid JSON", func(t *testing.T) {
		id := buildClientID()
		f.serve(t, id, "{ not json", 200, nil)
		_, err := f.find(id)
		expectInvalidMetadata(t, err, "not valid JSON")
	})
	invalid("rejects a client_id that does not match the URL", map[string]any{"client_id": buildClientID()}, "does not match its URL")
	invalid("rejects a document with a client_secret", map[string]any{"client_secret": "abc"}, "client_secret")
	for _, method := range []string{"client_secret_post", "client_secret_basic", "private_key_jwt"} {
		invalid("rejects the "+method+" auth method", map[string]any{"token_endpoint_auth_method": method}, "must allow the none method")
	}
	valid("accepts a document that supports none alongside other methods", map[string]any{
		"token_endpoint_auth_method":            "private_key_jwt",
		"token_endpoint_auth_methods_supported": []string{"none", "private_key_jwt"},
		"jwks_uri":                              "https://example.com/oauth/jwks.json",
	}, func(c *Client) bool { return c.GetString("clientType") == ClientPublic })
	invalid("rejects a document whose supported methods do not include none", map[string]any{
		"token_endpoint_auth_method":            "none",
		"token_endpoint_auth_methods_supported": []string{"private_key_jwt"},
	}, "token_endpoint_auth_method")
	invalid("rejects a document with private key material", map[string]any{
		"jwks": map[string]any{"keys": []any{map[string]any{"kty": "EC", "crv": "P-256", "x": "x", "y": "y", "d": "private"}}},
	}, "jwks.keys.0 jwks must not contain private key material")
	valid("accepts a document with public keys", map[string]any{
		"jwks": map[string]any{"keys": []any{map[string]any{"kty": "EC", "crv": "P-256", "x": "x", "y": "y"}}},
	}, nil)
	invalid("rejects a document without redirect_uris", map[string]any{"redirect_uris": []string{}}, "redirect_uris Too small")
	invalid("rejects an http redirect URI", map[string]any{"redirect_uris": []string{"http://example.com/callback"}}, "redirect_uris.0 Invalid redirect URI")
	invalid("rejects a missing client_name", map[string]any{"client_name": nil}, "client_name Invalid input: expected string, received undefined")
	invalid("rejects an http logo_uri", map[string]any{"logo_uri": "http://example.com/logo.png"}, "logo_uri Invalid URL")

	t.Run("rejects a document that is not JSON", func(t *testing.T) {
		id := buildClientID()
		f.serve(t, id, buildDocument(id, nil), 200, map[string]string{"Content-Type": "text/plain"})
		_, err := f.find(id)
		expectInvalidMetadata(t, err, "must be JSON")
	})

	t.Run("rejects a document with a second content type", func(t *testing.T) {
		id := buildClientID()
		f.serve(t, id, buildDocument(id, nil), 200, nil)
		h := *f.h
		h.cfg.HTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			res, err := f.web.RoundTrip(req)
			if err == nil {
				res.Header.Add("Content-Type", "text/html")
			}
			return res, err
		})}
		_, err := h.findOrFetchClient(context.Background(), f.app, id, policy.NewActor(nil, f.team))
		expectInvalidMetadata(t, err, "must be JSON")
	})

	t.Run("accepts a structured JSON content type", func(t *testing.T) {
		id := buildClientID()
		f.serve(t, id, buildDocument(id, nil), 200, map[string]string{"Content-Type": "application/ld+json; charset=utf-8"})
		if c, err := f.find(id); c == nil || err != nil {
			t.Fatalf("client = %v, err = %v", c, err)
		}
	})

	t.Run("not a document hosted by this installation", func(t *testing.T) {
		id := "https://" + uuid.NewString() + ".outline.dev/client.json"
		f.serve(t, id, buildDocument(id, nil), 200, nil)
		if c, err := f.find(id); c != nil || err != nil || f.web.Requests(id) != 0 {
			t.Fatalf("client = %v, err = %v, requests = %d", c, err, f.web.Requests(id))
		}
	})

	// The HTTP client connects to the IDNA mapping of a host, so a
	// fullwidth letter, a fullwidth dot or a soft hyphen names this
	// installation as well.
	for _, host := range []string{"app.outline.ｄev", "app.outline．dev", "app.outline.d­ev"} {
		t.Run("not a document hosted by this installation under "+host, func(t *testing.T) {
			id := "https://" + host + "/client.json"
			f.serve(t, id, buildDocument(id, nil), 200, nil)
			if c, err := f.find(id); c != nil || err != nil || f.web.Requests(id) != 0 {
				t.Fatalf("client = %v, err = %v, requests = %d", c, err, f.web.Requests(id))
			}
		})
	}

	t.Run("keeps changes made while the document is fetched", func(t *testing.T) {
		cached := f.cached(t, map[string]any{"metadataExpiresAt": time.Now().Add(-time.Second)})
		id := cached.ClientID()
		f.serve(t, id, buildDocument(id, nil), 200, nil)
		avatar := files.URLForKey(logoKeyPrefix(cached.Id) + strings.Repeat("ab", 32) + ".png")
		h := *f.h
		h.cfg.HTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			// The logo task stores a copy meanwhile.
			if _, err := f.app.NonconcurrentDB().Update(ClientsCollection, dbx.Params{"avatarUrl": avatar},
				dbx.HashExp{"id": cached.Id}).Execute(); err != nil {
				return nil, err
			}
			return f.web.RoundTrip(req)
		})}
		c, err := h.findOrFetchClient(context.Background(), f.app, id, policy.NewActor(nil, f.team))
		if err != nil || c == nil {
			t.Fatalf("client = %v, err = %v", c, err)
		}
		if reloaded, _ := FindClient(f.app, cached.Id); reloaded.GetString("avatarUrl") != avatar {
			t.Fatalf("avatarUrl = %q, want the copy stored meanwhile", reloaded.GetString("avatarUrl"))
		}
	})

	valid("accepts a loopback redirect URI", map[string]any{"redirect_uris": []string{"http://127.0.0.1:33418/callback"}},
		func(c *Client) bool { return strings.Join(c.RedirectURIs(), ",") == "http://127.0.0.1:33418/callback" })
}

// png is a 1x1 PNG image.
const png = "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\rIDATx\xdacd`\xf8\x0f\x00\x02\x87\x01\x80\xeb\x47\xba\x92\x00\x00\x00\x00IEND\xaeB`\x82"

func TestUploadLogo(t *testing.T) {
	f := newCIMDFixture(t, Config{})
	logoURL := func() string { return "https://" + uuid.NewString() + ".example.com/logo.png" }
	serveLogo := func(url, body string, status int, header map[string]string) {
		h := map[string]string{"Content-Type": "image/png"}
		maps.Copy(h, header)
		f.web.Handle(url, testutil.WebResponse{Status: status, Header: h, Body: body})
	}
	upload := func(c *Client, url string) error {
		return f.h.uploadLogo(context.Background(), f.app, logoProps{OAuthClientID: c.Id, LogoURL: url})
	}
	avatar := func(c *Client) string {
		reloaded, err := FindClient(f.app, c.Id)
		if err != nil || reloaded == nil {
			t.Fatal(err)
		}
		return reloaded.GetString("avatarUrl")
	}

	t.Run("stores the logo and updates the client", func(t *testing.T) {
		c := f.cached(t, nil)
		url := logoURL()
		serveLogo(url, png, 200, nil)
		if err := upload(c, url); err != nil {
			t.Fatal(err)
		}
		got := avatar(c)
		if !strings.Contains(got, "oauth-clients/") || strings.Contains(got, "example.com") {
			t.Fatalf("avatarUrl = %q", got)
		}
		if exists, _ := f.h.cfg.Storage.Exists(logoKeyFromURL(c.Id, got)); !exists {
			t.Fatal("the logo was not stored")
		}
	})

	t.Run("stores a separate file for each client", func(t *testing.T) {
		first, second := f.cached(t, nil), f.cached(t, nil)
		url := logoURL()
		serveLogo(url, png, 200, nil)
		if err := errors.Join(upload(first, url), upload(second, url)); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(avatar(first), first.Id) || !strings.Contains(avatar(second), second.Id) {
			t.Fatalf("avatarUrls %q, %q", avatar(first), avatar(second))
		}
	})

	t.Run("not content that is not an image", func(t *testing.T) {
		c := f.cached(t, nil)
		url := logoURL()
		serveLogo(url, "<html><script>alert(1)</script></html>", 200, nil)
		if err := upload(c, url); err != nil || avatar(c) != "" {
			t.Fatalf("err = %v, avatarUrl = %q", err, avatar(c))
		}
	})

	t.Run("does not follow redirects", func(t *testing.T) {
		c := f.cached(t, nil)
		url, target := logoURL(), logoURL()
		serveLogo(target, png, 200, nil)
		serveLogo(url, "", 302, map[string]string{"Location": target})
		if err := upload(c, url); err != nil || avatar(c) != "" || f.web.Requests(target) != 0 {
			t.Fatalf("err = %v, avatarUrl = %q", err, avatar(c))
		}
	})

	t.Run("rejects a logo larger than the limit", func(t *testing.T) {
		c := f.cached(t, nil)
		url := logoURL()
		serveLogo(url, png+strings.Repeat("\x00", maxLogoSize), 200, nil)
		if err := upload(c, url); err == nil || avatar(c) != "" {
			t.Fatalf("err = %v, avatarUrl = %q", err, avatar(c))
		}
	})

	t.Run("does not restore a client deleted while the logo is fetched", func(t *testing.T) {
		c := f.cached(t, nil)
		url := logoURL()
		serveLogo(url, png, 200, nil)
		h := *f.h
		h.cfg.HTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			reloaded, err := FindClient(f.app, c.Id)
			if err != nil || reloaded == nil {
				return nil, errors.Join(err, errors.New("no client"))
			}
			reloaded.Set("deletedAt", time.Now())
			if err := f.app.Save(reloaded.Record); err != nil {
				return nil, err
			}
			return f.web.RoundTrip(req)
		})}
		if err := h.uploadLogo(context.Background(), f.app, logoProps{OAuthClientID: c.Id, LogoURL: url}); err != nil {
			t.Fatal(err)
		}
		if found, _ := FindClient(f.app, c.Id); found != nil {
			t.Fatal("the deleted client was restored")
		}
		sum := sha256.Sum256([]byte(png))
		if exists, _ := f.h.cfg.Storage.Exists(logoKeyPrefix(c.Id) + hex.EncodeToString(sum[:]) + ".png"); exists {
			t.Fatal("kept the logo of the deleted client")
		}
	})

	t.Run("deletes the replaced logo, and the logo of a deleted client", func(t *testing.T) {
		c := f.cached(t, nil)
		url := logoURL()
		serveLogo(url, png, 200, nil)
		if err := upload(c, url); err != nil {
			t.Fatal(err)
		}
		first := logoKeyFromURL(c.Id, avatar(c))
		gif := "GIF89a\x01\x00\x01\x00"
		serveLogo(url, gif, 200, map[string]string{"Content-Type": "image/gif"})
		if err := upload(c, url); err != nil {
			t.Fatal(err)
		}
		second := logoKeyFromURL(c.Id, avatar(c))
		if exists, _ := f.h.cfg.Storage.Exists(first); exists || second == "" {
			t.Fatalf("the replaced logo %s was kept", first)
		}
		reloaded, _ := FindClient(f.app, c.Id)
		reloaded.Set("deletedAt", time.Now())
		if err := f.app.Save(reloaded.Record); err != nil {
			t.Fatal(err)
		}
		if exists, _ := f.h.cfg.Storage.Exists(second); exists {
			t.Fatal("the logo of the deleted client was kept")
		}
	})
}

// roundTripFunc is an http.RoundTripper that calls itself.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestRevokeDynamicClientsRequiresTeam(t *testing.T) {
	app := testutil.App(t)
	if n, err := revokeDynamicClients(app, ""); err == nil || n != 0 {
		t.Fatalf("revoked %d grants without a team, err = %v", n, err)
	}
}

func TestDetectImageType(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{png, "png"},
		{"\xff\xd8\xff\xe0", "jpg"},
		{"GIF87a", "gif"},
		{"GIF89a", "gif"},
		{"RIFF\x00\x00\x00\x00WEBPVP8 ", "webp"},
		{"<svg></svg>", ""},
		{"", ""},
	} {
		if _, ext := files.DetectImageType([]byte(tc.body)); ext != tc.want {
			t.Errorf("DetectImageType(%q) = %q, want %q", tc.body, ext, tc.want)
		}
	}
}

func TestLogoKeyFromURL(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	key := logoKeyPrefix("client") + hash + ".png"
	for _, tc := range []struct{ url, want string }{
		{files.URLForKey(key), key},
		{"", ""},
		{"https://example.com/logo.png", ""},
		{"https://evil.example.com" + files.URLForKey(key), ""},
		{files.URLForKey(logoKeyPrefix("other") + hash + ".png"), ""},
		{files.URLForKey(logoKeyPrefix("client") + "logo.png"), ""},
	} {
		if got := logoKeyFromURL("client", tc.url); got != tc.want {
			t.Errorf("logoKeyFromURL(%q) = %q, want %q", tc.url, got, tc.want)
		}
	}
}
