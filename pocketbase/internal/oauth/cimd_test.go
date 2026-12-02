package oauth_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/oauth"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// These tests mirror the "client ID metadata documents" tests of
// server/routes/oauth/oauth.test.ts and the metadata document tests of
// oauthClients.info in oauthClients.test.ts. The MCP call at the end of
// the Node flow test waits for the MCP endpoint's port.

const cimdRedirectURI = "https://example.com/callback"

// cimdFixture is a cloud hosted workspace on workspaceHost whose metadata
// documents come from web.
func cimdFixture(t *testing.T, preferences map[string]any) (*fixture, *testutil.Web) {
	t.Helper()
	web := &testutil.Web{}
	return cloudFixture(t, oauth.Config{HTTPClient: web.Client()}, preferences), web
}

func newClientID() string {
	return "https://" + uuid.NewString() + ".example.com/oauth/client.json"
}

// serveDocument serves a metadata document for clientID.
func serveDocument(t *testing.T, web *testutil.Web, clientID string, redirectURIs ...string) {
	t.Helper()
	doc := map[string]any{"client_id": clientID, "client_name": "Example MCP Client", "redirect_uris": redirectURIs}
	if len(redirectURIs) == 0 {
		doc["redirect_uris"] = []string{cimdRedirectURI}
		doc["token_endpoint_auth_method"] = "none"
	}
	web.Handle(clientID, testutil.WebResponse{Header: map[string]string{"Content-Type": "application/json"}, Body: jsonString(t, doc)})
}

func (f *fixture) authorizeOnWorkspace(t *testing.T, user *core.Record, body map[string]any) testutil.Response {
	t.Helper()
	return f.do(t, request{path: "/oauth/authorize", json: body, header: map[string]string{
		"host": workspaceHost, "Authorization": "Bearer " + testutil.Session(t, f.app, user)}})
}

func cimdAuthorizeBody(clientID, challenge string) map[string]any {
	return map[string]any{
		"client_id": clientID, "response_type": "code", "redirect_uri": cimdRedirectURI, "state": "state",
		"scope": "read write", "code_challenge": challenge, "code_challenge_method": "S256",
	}
}

func codeFrom(t *testing.T, res testutil.Response) string {
	t.Helper()
	res.Expect(t, http.StatusFound)
	location, err := url.Parse(res.Header().Get("Location"))
	if err != nil || location.Query().Get("code") == "" {
		t.Fatalf("no code in %q", res.Header().Get("Location"))
	}
	return location.Query().Get("code")
}

func TestMetadataDocumentClients(t *testing.T) {
	t.Run("authorizes on a subdomain, then exchanges and refreshes at the root", func(t *testing.T) {
		f, web := cimdFixture(t, nil)
		clientID := newClientID()
		serveDocument(t, web, clientID)
		verifier, challenge := pkcePair()

		code := codeFrom(t, f.authorizeOnWorkspace(t, f.user, cimdAuthorizeBody(clientID, challenge)))
		client := f.storedClient(t, clientID)
		if client.GetString("teamId") != "" || !client.IsCIMD() {
			t.Fatalf("unexpected client %v", client.FieldsData())
		}

		res := f.token(t, map[string]string{"grant_type": "authorization_code", "code": code,
			"redirect_uri": cimdRedirectURI, "client_id": clientID, "code_verifier": verifier})
		expectTokens(t, res)
		refresh := res.JSON["refresh_token"].(string)
		expectTokens(t, f.token(t, map[string]string{"grant_type": "refresh_token", "refresh_token": refresh, "client_id": clientID}))
	})

	t.Run("rejects a client secret", func(t *testing.T) {
		f, web := cimdFixture(t, nil)
		clientID := newClientID()
		serveDocument(t, web, clientID)
		verifier, challenge := pkcePair()
		code := codeFrom(t, f.authorizeOnWorkspace(t, f.user, cimdAuthorizeBody(clientID, challenge)))

		res := f.token(t, map[string]string{"grant_type": "authorization_code", "code": code, "redirect_uri": cimdRedirectURI,
			"client_id": clientID, "client_secret": "guess", "code_verifier": verifier}).Expect(t, http.StatusBadRequest)
		if !strings.Contains(res.JSON["error_description"].(string), "client is invalid") {
			t.Fatalf("unexpected body %v", res.JSON)
		}
	})

	t.Run("a distinct error when the metadata document cannot be loaded", func(t *testing.T) {
		f, web := cimdFixture(t, nil)
		clientID := newClientID()
		web.Handle(clientID, testutil.WebResponse{Status: http.StatusServiceUnavailable, Body: "error"})
		_, challenge := pkcePair()

		res := f.authorizeOnWorkspace(t, f.user, cimdAuthorizeBody(clientID, challenge))
		expectNoRedirect(t, res, http.StatusUnprocessableEntity)
		if res.JSON["error"] != "invalid_client" || !strings.Contains(res.JSON["error_description"].(string), "status 503") {
			t.Fatalf("unexpected body %v", res.JSON)
		}
	})

	t.Run("not when MCP is disabled", func(t *testing.T) {
		f, web := cimdFixture(t, map[string]any{"mcp": false})
		clientID := newClientID()
		serveDocument(t, web, clientID)
		_, challenge := pkcePair()

		expectNoRedirect(t, f.authorizeOnWorkspace(t, f.user, cimdAuthorizeBody(clientID, challenge)), http.StatusForbidden)
	})

	t.Run("a loopback redirect URI on another port", func(t *testing.T) {
		f, web := cimdFixture(t, nil)
		clientID := newClientID()
		serveDocument(t, web, clientID, "http://localhost/callback")
		_, challenge := pkcePair()
		body := cimdAuthorizeBody(clientID, challenge)
		body["redirect_uri"] = "http://localhost:54321/callback"
		delete(body, "scope")

		res := f.authorizeOnWorkspace(t, f.user, body).Expect(t, http.StatusFound)
		if !strings.HasPrefix(res.Header().Get("Location"), "http://localhost:54321/callback?code=") {
			t.Fatalf("redirected to %q", res.Header().Get("Location"))
		}
	})

	t.Run("not a redirect URI missing from the document", func(t *testing.T) {
		f, web := cimdFixture(t, nil)
		clientID := newClientID()
		serveDocument(t, web, clientID)
		_, challenge := pkcePair()
		body := cimdAuthorizeBody(clientID, challenge)
		body["redirect_uri"] = "https://attacker.example.com/callback"

		if res := f.authorizeOnWorkspace(t, f.user, body); res.Code == http.StatusFound {
			t.Fatalf("redirected to %q", res.Header().Get("Location"))
		}
	})

	t.Run("requires PKCE with S256", func(t *testing.T) {
		f, web := cimdFixture(t, nil)
		clientID := newClientID()
		serveDocument(t, web, clientID)
		verifier, _ := pkcePair()
		body := map[string]any{"client_id": clientID, "response_type": "code", "redirect_uri": cimdRedirectURI, "state": "state"}

		f.authorizeOnWorkspace(t, f.user, body).Expect(t, http.StatusBadRequest)
		body["code_challenge"], body["code_challenge_method"] = verifier, "plain"
		f.authorizeOnWorkspace(t, f.user, body).Expect(t, http.StatusBadRequest)
	})
}

func TestInfoMetadataDocument(t *testing.T) {
	t.Run("fetches a client by its metadata document URL", func(t *testing.T) {
		web := &testutil.Web{}
		f := setupWith(t, auth.Config{}, oauth.Config{HTTPClient: web.Client()})
		clientID := newClientID()
		serveDocument(t, web, clientID, cimdRedirectURI)

		res := f.as(t, f.user).Post("/api/oauthClients.info", map[string]any{"clientId": clientID, "redirectUri": cimdRedirectURI}).Expect(t, http.StatusOK)
		data := res.Data()
		if data["name"] != "Example MCP Client" || data["clientId"] != clientID || data["clientSecret"] != nil {
			t.Fatalf("unexpected data %v", data)
		}
		if policies, ok := res.JSON["policies"].([]any); !ok || len(policies) != 0 {
			t.Fatalf("policies = %v", res.JSON["policies"])
		}
	})

	t.Run("not when MCP is disabled", func(t *testing.T) {
		web := &testutil.Web{}
		f := setupWith(t, auth.Config{}, oauth.Config{HTTPClient: web.Client()})
		f.team.Set("preferences", map[string]any{"mcp": false})
		if err := f.app.Save(f.team); err != nil {
			t.Fatal(err)
		}
		clientID := newClientID()
		web.Handle(clientID, testutil.WebResponse{Status: http.StatusNotFound})

		f.as(t, f.user).Post("/api/oauthClients.info", map[string]any{"clientId": clientID}).Expect(t, http.StatusForbidden)
		if web.Requests(clientID) != 0 {
			t.Fatal("fetched the metadata document")
		}
	})

	t.Run("a distinct error when a metadata document cannot be fetched", func(t *testing.T) {
		web := &testutil.Web{}
		f := setupWith(t, auth.Config{}, oauth.Config{HTTPClient: web.Client()})
		clientID := newClientID()
		web.Handle(clientID, testutil.WebResponse{Status: http.StatusNotFound})

		res := f.as(t, f.user).Post("/api/oauthClients.info", map[string]any{"clientId": clientID}).Expect(t, http.StatusUnprocessableEntity)
		if res.JSON["error"] != "invalid_client_metadata" || !strings.Contains(res.JSON["message"].(string), "status 404") {
			t.Fatalf("unexpected body %v", res.JSON)
		}
	})
}
