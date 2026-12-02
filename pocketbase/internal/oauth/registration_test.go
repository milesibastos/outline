package oauth_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/oauth"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// These tests mirror the #oauth.register, RFC 7592 management and
// discovery tests of server/routes/oauth/oauth.test.ts.

// cloudFixture is a cloud hosted deployment with a workspace on the acme
// subdomain.
func cloudFixture(t *testing.T, cfg oauth.Config, preferences map[string]any) *fixture {
	t.Helper()
	f := setupWith(t, cloud, cfg)
	f.team.Set("subdomain", "acme")
	if preferences != nil {
		f.team.Set("preferences", preferences)
	}
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	return f
}

const workspaceHost = "acme.outline.dev"

func (f *fixture) register(t *testing.T, host string, body map[string]any) testutil.Response {
	t.Helper()
	return f.do(t, request{path: "/oauth/register", json: body, header: map[string]string{"host": host}})
}

func registerBody(extra map[string]any) map[string]any {
	body := map[string]any{"client_name": "Test Client", "redirect_uris": []string{"https://example.com/callback"}}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

func (f *fixture) storedClient(t *testing.T, clientID string) *oauth.Client {
	t.Helper()
	c, err := oauth.FindClientByClientID(f.app, clientID)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRegister(t *testing.T) {
	t.Run("public client", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		res := f.register(t, workspaceHost, registerBody(map[string]any{"client_name": "Test MCP Client"})).Expect(t, http.StatusCreated)
		b := res.JSON
		id, _ := b["client_id"].(string)
		issued, _ := b["client_id_issued_at"].(float64)
		token, _ := b["registration_access_token"].(string)
		if id == "" || issued <= 0 || b["client_secret"] != nil || b["client_secret_expires_at"] != nil ||
			b["client_name"] != "Test MCP Client" || fmt.Sprint(b["redirect_uris"]) != "[https://example.com/callback]" ||
			fmt.Sprint(b["grant_types"]) != "[authorization_code refresh_token]" || fmt.Sprint(b["response_types"]) != "[code]" ||
			b["token_endpoint_auth_method"] != "none" || !strings.HasPrefix(token, "ol_rat_") ||
			b["registration_client_uri"] != "https://acme.outline.dev/oauth/register/"+id {
			t.Fatalf("unexpected body %v", b)
		}
		c := f.storedClient(t, id)
		if c == nil || c.GetString("teamId") != f.team.Id || c.GetString("createdById") != "" ||
			c.GetString("clientType") != oauth.ClientPublic || c.GetBool("published") {
			t.Fatalf("unexpected client %v", c)
		}
		if f.published.count("oauthClients.create") != 1 {
			t.Fatal("no create event")
		}
	})

	t.Run("native app with a private-use scheme", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		res := f.register(t, workspaceHost, registerBody(map[string]any{"redirect_uris": []string{"com.example.app:/oauth2redirect"}}))
		res.Expect(t, http.StatusCreated)
		if fmt.Sprint(res.JSON["redirect_uris"]) != "[com.example.app:/oauth2redirect]" {
			t.Fatalf("unexpected body %v", res.JSON)
		}
	})

	t.Run("confidential client", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		res := f.register(t, workspaceHost, registerBody(map[string]any{"token_endpoint_auth_method": "client_secret_post"}))
		res.Expect(t, http.StatusCreated)
		secret, _ := res.JSON["client_secret"].(string)
		if !strings.HasPrefix(secret, oauth.ClientSecretPrefix) || res.JSON["client_secret_expires_at"] != float64(0) ||
			res.JSON["token_endpoint_auth_method"] != "client_secret_post" {
			t.Fatalf("unexpected body %v", res.JSON)
		}
		if f.storedClient(t, res.JSON["client_id"].(string)).GetString("clientType") != oauth.ClientConfidential {
			t.Fatal("the client is not confidential")
		}
	})

	t.Run("client_uri, and logo_uri in the background", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		res := f.register(t, workspaceHost, registerBody(map[string]any{"client_uri": "https://example.com", "logo_uri": "https://example.com/logo.png"}))
		res.Expect(t, http.StatusCreated)
		if res.JSON["client_uri"] != "https://example.com" || res.JSON["logo_uri"] != nil {
			t.Fatalf("unexpected body %v", res.JSON)
		}
		c := f.storedClient(t, res.JSON["client_id"].(string))
		if c.GetString("avatarUrl") != "" {
			t.Fatal("the logo was stored before it was uploaded")
		}
		jobs := f.jobs.Named(oauth.UploadLogoTask)
		want := `{"oauthClientId":"` + c.Id + `","logoUrl":"https://example.com/logo.png"}`
		if len(jobs) != 1 || jsonString(t, jobs[0]) != want {
			t.Fatalf("jobs = %v", jobs)
		}
	})

	t.Run("client_name with a URL", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		name := "DCR config for Client (https://example.com/mcp)"
		res := f.register(t, workspaceHost, registerBody(map[string]any{"client_name": name})).Expect(t, http.StatusCreated)
		if res.JSON["client_name"] != name {
			t.Fatalf("unexpected body %v", res.JSON)
		}
	})

	t.Run("without client_name", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		res := f.register(t, workspaceHost, map[string]any{"redirect_uris": []string{"https://example.com/callback"}}).Expect(t, http.StatusCreated)
		if res.JSON["client_name"] != "Untitled application" {
			t.Fatalf("unexpected body %v", res.JSON)
		}
	})

	t.Run("the maximum number of redirect_uris", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		uris := make([]string, oauth.MaxRedirectURIs)
		for i := range uris {
			uris[i] = fmt.Sprintf("https://example.com/callback/%d", i)
		}
		f.register(t, workspaceHost, registerBody(map[string]any{"redirect_uris": uris})).Expect(t, http.StatusCreated)
	})
}

func TestRegisterRejects(t *testing.T) {
	tooMany := make([]string, oauth.MaxRedirectURIs+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("https://example.com/callback/%d", i)
	}
	for name, tc := range map[string]struct {
		body        map[string]any
		code, error string
	}{
		"missing redirect_uris":    {map[string]any{"client_name": "Test Client"}, "invalid_request", "redirect_uris: Required"},
		"empty redirect_uris":      {registerBody(map[string]any{"redirect_uris": []string{}}), "invalid_request", "redirect_uris: Too small"},
		"duplicate redirect_uris":  {registerBody(map[string]any{"redirect_uris": []string{"https://example.com/callback", "https://example.com/callback"}}), "invalid_request", "Must not contain duplicate urls"},
		"too many redirect_uris":   {registerBody(map[string]any{"redirect_uris": tooMany}), "invalid_request", "redirect_uris: expected array to have <=20 items, received 21"},
		"unsupported grant types":  {registerBody(map[string]any{"grant_types": []string{"client_credentials"}}), "invalid_request", "Invalid option"},
		"an invalid client_uri":    {registerBody(map[string]any{"client_uri": "not a url"}), "invalid_request", "client_uri: Invalid URL"},
		"an invalid contact":       {registerBody(map[string]any{"contacts": []string{"nobody"}}), "invalid_request", "Invalid email address"},
		"an unknown auth method":   {registerBody(map[string]any{"token_endpoint_auth_method": "private_key_jwt"}), "invalid_request", "token_endpoint_auth_method: Invalid option"},
		"an empty client_name":     {registerBody(map[string]any{"client_name": ""}), "invalid_request", "client_name: Too small"},
		"a too long client_name":   {registerBody(map[string]any{"client_name": strings.Repeat("a", oauth.MaxNameLength+1)}), "invalid_request", "client_name: Too big"},
		"a non-string client_name": {registerBody(map[string]any{"client_name": 1}), "invalid_request", "client_name"},
	} {
		t.Run(name, func(t *testing.T) {
			f := cloudFixture(t, oauth.Config{}, nil)
			expectOAuthError(t, f.register(t, workspaceHost, tc.body), http.StatusBadRequest, tc.code, tc.error)
		})
	}

	for _, uri := range []string{
		"not-a-url",
		"http://evil.com/callback",
		"https://example.com/callback#fragment",
		"*",
		"ftp://example.com/callback",
		"https:/example.com/callback",
	} {
		t.Run("invalid redirect_uri "+uri, func(t *testing.T) {
			f := cloudFixture(t, oauth.Config{}, nil)
			res := f.register(t, workspaceHost, registerBody(map[string]any{"redirect_uris": []string{"https://example.com/callback", uri}}))
			res.Expect(t, http.StatusBadRequest)
			if res.JSON["error"] != "invalid_redirect_uri" || res.JSON["error_description"] != "Invalid redirect URI: "+uri {
				t.Fatalf("unexpected body %v", res.JSON)
			}
		})
	}

	t.Run("unknown workspace", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		f.register(t, "invalid-acme.outline.dev", registerBody(nil)).Expect(t, http.StatusNotFound)
	})

	t.Run("the root domain", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		f.register(t, "app.outline.dev", registerBody(nil)).Expect(t, http.StatusNotFound)
	})

	t.Run("MCP disabled", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, map[string]any{"mcp": false})
		f.register(t, workspaceHost, registerBody(nil)).Expect(t, http.StatusNotFound)
	})

	t.Run("DCR disabled", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{DisableDCR: true}, nil)
		f.register(t, workspaceHost, registerBody(nil)).Expect(t, http.StatusNotFound)
	})

	t.Run("rate limited", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		for range 5 {
			f.register(t, workspaceHost, registerBody(nil)).Expect(t, http.StatusCreated)
		}
		expectOAuthError(t, f.register(t, workspaceHost, registerBody(nil)), http.StatusTooManyRequests, "server_error", "Rate limit exceeded")
	})
}

// registered is a client registered through DCR, with its registration
// access token.
type registered struct {
	clientID, token string
	redirectURIs    []any
}

func (f *fixture) registered(t *testing.T, extra map[string]any) registered {
	t.Helper()
	res := f.register(t, workspaceHost, registerBody(extra)).Expect(t, http.StatusCreated)
	uris, _ := res.JSON["redirect_uris"].([]any)
	return registered{res.JSON["client_id"].(string), res.JSON["registration_access_token"].(string), uris}
}

func (f *fixture) manage(t *testing.T, method, clientID, token string, body map[string]any) testutil.Response {
	t.Helper()
	header := map[string]string{"host": workspaceHost}
	if token != "" {
		header["Authorization"] = "Bearer " + token
	}
	return f.do(t, request{method: method, path: "/oauth/register/" + clientID, json: body, header: header})
}

func TestReadRegistration(t *testing.T) {

	t.Run("returns the metadata", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		r := f.registered(t, nil)
		res := f.manage(t, http.MethodGet, r.clientID, r.token, nil).Expect(t, http.StatusOK)
		if res.JSON["client_id"] != r.clientID || res.JSON["client_name"] != "Test Client" ||
			fmt.Sprint(res.JSON["redirect_uris"]) != "[https://example.com/callback]" || res.JSON["registration_access_token"] != nil {
			t.Fatalf("unexpected body %v", res.JSON)
		}
	})

	t.Run("without the secret of a confidential client", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		r := f.registered(t, map[string]any{"client_name": "Confidential Read Test", "token_endpoint_auth_method": "client_secret_post"})
		res := f.manage(t, http.MethodGet, r.clientID, r.token, nil).Expect(t, http.StatusOK)
		if _, ok := res.JSON["client_secret"]; ok {
			t.Fatalf("unexpected body %v", res.JSON)
		}
		if _, ok := res.JSON["client_secret_expires_at"]; ok {
			t.Fatalf("unexpected body %v", res.JSON)
		}
	})

	t.Run("401 without the authorization header", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		r := f.registered(t, nil)
		expectOAuthError(t, f.manage(t, http.MethodGet, r.clientID, "", nil), http.StatusUnauthorized, "invalid_client", "Missing or invalid Authorization header")
	})

	t.Run("401 with an invalid token", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		r := f.registered(t, nil)
		expectOAuthError(t, f.manage(t, http.MethodGet, r.clientID, "ol_rat_invalidtoken", nil), http.StatusUnauthorized, "invalid_client", "Invalid registration access token")
	})

	t.Run("401 when the token is another client's", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		one := f.registered(t, nil)
		two := f.registered(t, map[string]any{"client_name": "Other Client"})
		expectOAuthError(t, f.manage(t, http.MethodGet, two.clientID, one.token, nil), http.StatusUnauthorized, "invalid_client", "Token does not match the specified client")
	})
}

func TestUpdateRegistration(t *testing.T) {
	update := map[string]any{"client_name": "Updated Client", "redirect_uris": []string{"https://example.com/new-callback"}}

	t.Run("updates the metadata and rotates the token", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		r := f.registered(t, nil)
		res := f.manage(t, http.MethodPut, r.clientID, r.token, update).Expect(t, http.StatusOK)
		token, _ := res.JSON["registration_access_token"].(string)
		if res.JSON["client_name"] != "Updated Client" || fmt.Sprint(res.JSON["redirect_uris"]) != "[https://example.com/new-callback]" ||
			res.JSON["client_id"] != r.clientID || token == "" || token == r.token ||
			!strings.HasSuffix(res.JSON["registration_client_uri"].(string), "/oauth/register/"+r.clientID) {
			t.Fatalf("unexpected body %v", res.JSON)
		}
		f.manage(t, http.MethodGet, r.clientID, r.token, nil).Expect(t, http.StatusUnauthorized)
		f.manage(t, http.MethodGet, r.clientID, token, nil).Expect(t, http.StatusOK)
	})

	t.Run("401 without authorization", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		r := f.registered(t, nil)
		f.manage(t, http.MethodPut, r.clientID, "", update).Expect(t, http.StatusUnauthorized)
	})

	t.Run("rotates the token for one of concurrent updates", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		r := f.registered(t, nil)
		var wg sync.WaitGroup
		statuses := make([]int, 2)
		for i := range statuses {
			wg.Add(1)
			go func() {
				defer wg.Done()
				statuses[i] = f.manage(t, http.MethodPut, r.clientID, r.token, update).Code
			}()
		}
		wg.Wait()
		slices.Sort(statuses)
		if !slices.Equal(statuses, []int{http.StatusOK, http.StatusUnauthorized}) {
			t.Fatalf("statuses = %v", statuses)
		}
	})

	t.Run("does not restore a client deleted meanwhile", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		r := f.registered(t, nil)
		f.manage(t, http.MethodDelete, r.clientID, r.token, nil).Expect(t, http.StatusNoContent)
		f.manage(t, http.MethodPut, r.clientID, r.token, update).Expect(t, http.StatusUnauthorized)
		if f.storedClient(t, r.clientID) != nil {
			t.Fatal("the deleted client was restored")
		}
	})

	t.Run("rejects an invalid redirect_uri", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		r := f.registered(t, nil)
		body := map[string]any{"client_name": "Updated Client", "redirect_uris": []string{"http://evil.com/callback"}}
		expectOAuthError(t, f.manage(t, http.MethodPut, r.clientID, r.token, body), http.StatusBadRequest, "invalid_redirect_uri", "Invalid redirect URI")
		if got := f.storedClient(t, r.clientID).RedirectURIs(); fmt.Sprint(got) != fmt.Sprint(r.redirectURIs) {
			t.Fatalf("redirect URIs changed to %v", got)
		}
	})

	t.Run("rejects an invalid body", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		r := f.registered(t, nil)
		body := map[string]any{"client_name": "", "redirect_uris": []string{}}
		expectOAuthError(t, f.manage(t, http.MethodPut, r.clientID, r.token, body), http.StatusBadRequest, "invalid_request", "client_name: Too small")
	})
}

func TestDeleteRegistration(t *testing.T) {

	t.Run("deletes the client", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		r := f.registered(t, nil)
		f.manage(t, http.MethodDelete, r.clientID, r.token, nil).Expect(t, http.StatusNoContent)
		if f.storedClient(t, r.clientID) != nil {
			t.Fatal("the client was not deleted")
		}
		if f.published.count("oauthClients.delete") != 1 {
			t.Fatal("no delete event, so the grants would not be revoked")
		}
	})

	t.Run("401 without authorization", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		r := f.registered(t, nil)
		f.manage(t, http.MethodDelete, r.clientID, "", nil).Expect(t, http.StatusUnauthorized)
	})
}

func (f *fixture) get(t *testing.T, path, host string) testutil.Response {
	t.Helper()
	header := map[string]string{}
	if host != "" {
		header["host"] = host
	}
	return f.do(t, request{method: http.MethodGet, path: path, header: header})
}

func TestAuthorizationServerMetadata(t *testing.T) {
	const path = "/.well-known/oauth-authorization-server"

	t.Run("metadata", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		b := f.get(t, path, "app.outline.dev").Expect(t, http.StatusOK).JSON
		for key, want := range map[string]string{
			"issuer":                                     "http://app.outline.dev",
			"authorization_endpoint":                     "http://app.outline.dev/oauth/authorize",
			"token_endpoint":                             "http://app.outline.dev/oauth/token",
			"revocation_endpoint":                        "http://app.outline.dev/oauth/revoke",
			"client_id_metadata_document_supported":      "true",
			"response_types_supported":                   "[code]",
			"response_modes_supported":                   "[query]",
			"grant_types_supported":                      "[authorization_code refresh_token]",
			"token_endpoint_auth_methods_supported":      "[client_secret_post none]",
			"revocation_endpoint_auth_methods_supported": "[client_secret_post none]",
			"code_challenge_methods_supported":           "[S256]",
			"scopes_supported":                           "[read write]",
		} {
			if got := fmt.Sprint(b[key]); got != want {
				t.Errorf("%s = %s, want %s", key, got, want)
			}
		}
		// Registration needs a workspace, which the root domain has not.
		if _, ok := b["registration_endpoint"]; ok {
			t.Fatal("registration is advertised on the root domain")
		}
	})

	t.Run("registration on a workspace subdomain", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		b := f.get(t, path, workspaceHost).Expect(t, http.StatusOK).JSON
		if !strings.HasSuffix(fmt.Sprint(b["registration_endpoint"]), "/oauth/register") || b["client_id_metadata_document_supported"] != true {
			t.Fatalf("unexpected body %v", b)
		}
	})

	t.Run("MCP disabled", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, map[string]any{"mcp": false})
		b := f.get(t, path, workspaceHost).Expect(t, http.StatusOK).JSON
		if _, ok := b["registration_endpoint"]; ok || b["client_id_metadata_document_supported"] != false {
			t.Fatalf("unexpected body %v", b)
		}
	})

	t.Run("metadata documents disabled", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{DisableCIMD: true}, nil)
		b := f.get(t, path, workspaceHost).Expect(t, http.StatusOK).JSON
		if !strings.HasSuffix(fmt.Sprint(b["registration_endpoint"]), "/oauth/register") || b["client_id_metadata_document_supported"] != false {
			t.Fatalf("unexpected body %v", b)
		}
	})

	t.Run("not at the /mcp suffix", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		f.get(t, path+"/mcp", "").Expect(t, http.StatusNotFound)
	})

	t.Run("custom port when self-hosted", func(t *testing.T) {
		f := setupWith(t, auth.Config{URL: "https://example.com:444"}, oauth.Config{})
		b := f.get(t, path, "example.com").Expect(t, http.StatusOK).JSON
		for _, key := range []string{"issuer", "authorization_endpoint", "token_endpoint", "revocation_endpoint"} {
			if !strings.Contains(fmt.Sprint(b[key]), ":444") {
				t.Errorf("%s = %v", key, b[key])
			}
		}
		// A self-hosted deployment has one workspace, so it may register.
		if _, ok := b["registration_endpoint"]; !ok {
			t.Fatal("registration is not advertised")
		}
	})

	t.Run("an origin without the default port when self-hosted", func(t *testing.T) {
		f := setupWith(t, auth.Config{URL: "https://Example.com:443/"}, oauth.Config{})
		b := f.get(t, path, "example.com").Expect(t, http.StatusOK).JSON
		if b["issuer"] != "https://example.com" || b["token_endpoint"] != "https://example.com/oauth/token" {
			t.Fatalf("unexpected body %v", b)
		}
	})
}

func TestProtectedResourceMetadata(t *testing.T) {
	const path = "/.well-known/oauth-protected-resource"

	t.Run("metadata", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, nil)
		for suffix, want := range map[string]string{"": "http://app.outline.dev", "/mcp": "http://app.outline.dev/mcp"} {
			b := f.get(t, path+suffix, "app.outline.dev").Expect(t, http.StatusOK).JSON
			servers, _ := b["authorization_servers"].([]any)
			if b["resource"] != want || b["resource_name"] != "Outline" || len(servers) != 1 || servers[0] != "http://app.outline.dev" ||
				fmt.Sprint(b["scopes_supported"]) != "[read write]" || fmt.Sprint(b["bearer_methods_supported"]) != "[header]" {
				t.Fatalf("unexpected body %v", b)
			}
		}
	})

	t.Run("404 when MCP is disabled", func(t *testing.T) {
		f := cloudFixture(t, oauth.Config{}, map[string]any{"mcp": false})
		f.get(t, path, workspaceHost).Expect(t, http.StatusNotFound)
	})

	t.Run("custom port when self-hosted", func(t *testing.T) {
		f := setupWith(t, auth.Config{URL: "https://example.com:444"}, oauth.Config{})
		b := f.get(t, path, "example.com").Expect(t, http.StatusOK).JSON
		servers, _ := b["authorization_servers"].([]any)
		if !strings.Contains(fmt.Sprint(b["resource"]), ":444") || len(servers) != 1 || !strings.Contains(fmt.Sprint(servers[0]), ":444") {
			t.Fatalf("unexpected body %v", b)
		}
	})
}

// TestRegisteredClientFlow registers a client and signs a user in with it,
// as an MCP client does on a workspace subdomain.
func TestRegisteredClientFlow(t *testing.T) {
	f := cloudFixture(t, oauth.Config{}, nil)
	r := f.registered(t, nil)
	client := f.storedClient(t, r.clientID)
	verifier, challenge := pkcePair()

	body := authorizeBody(*client)
	body["code_challenge"] = challenge
	res := f.do(t, request{path: "/oauth/authorize", json: body, header: map[string]string{
		"host": workspaceHost, "Authorization": "Bearer " + testutil.Session(t, f.app, f.user)}}).Expect(t, http.StatusFound)
	code := strings.Split(strings.Split(res.Header().Get("Location"), "code=")[1], "&")[0]

	res = f.token(t, map[string]string{"grant_type": "authorization_code", "code": code,
		"redirect_uri": client.RedirectURIs()[0], "client_id": r.clientID, "code_verifier": verifier})
	expectTokens(t, res)
}

// jsonString is v encoded as JSON, as a job queue stores task props.
func jsonString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
