package mcp_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/checks"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/comments"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/mcp"
	"github.com/milesibastos/outline/pocketbase/internal/oauth"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/users"
)

// These tests port server/routes/mcp/index.test.ts, with the helpers of
// server/test/McpHelper.ts.

const appURL = "https://app.outline.test"

// secretKey signs uploads and downloads.
var secretKey = strings.Repeat("ab", 32)

type fixture struct {
	app     core.App
	handler http.Handler
	team    *core.Record
	user    *core.Record
	client  oauth.Client
	content *content.Stub
	events  *testutil.Events
}

func setup(t *testing.T) *fixture { return setupWith(t, auth.Config{URL: appURL}) }

func setupWith(t *testing.T, cfg auth.Config) *fixture {
	t.Helper()
	app := testutil.App(t)
	checks.Register(app)
	stub, evs := &content.Stub{}, &testutil.Events{}
	deps := service.Deps{Auth: cfg, SecretKey: secretKey, Content: stub, Collab: stub, Jobs: &testutil.Jobs{}, Events: evs}.WithDefaults(app)

	// The API routes the tools call, registered as in main.go.
	repo.RegisterHooks(app, deps.Events)
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited, comments.Audited)...)
	filesConfig := files.Config{SecretKey: secretKey, URL: cfg.URL, Auth: cfg}
	files.RegisterWithConfig(app, filesConfig)
	collections.Register(app, deps)
	documents.Register(app, deps)
	comments.Register(app, deps)
	users.Register(app, deps)
	mcp.Register(app, deps, filesConfig)
	f := &fixture{app: app, content: stub, events: evs}
	f.team = testutil.Team(t, app, "Acme")
	f.user = testutil.User(t, app, f.team, "user@acme.test", "member")
	admin := testutil.User(t, app, f.team, "admin@acme.test", "admin")
	c, _, err := oauth.NewClient(app, secretKey, map[string]any{
		"name": "Test Client", "published": true, "clientType": "confidential",
		"teamId": f.team.Id, "createdById": admin.Id, "redirectUris": []string{"https://example.com/callback"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Save(c.Record); err != nil {
		t.Fatal(err)
	}
	f.client = c
	f.handler = testutil.Handler(t, app)
	return f
}

// token is buildOAuthAuthentication: an access token of user with the
// scopes (read, write and create when none are given).
func (f *fixture) token(t *testing.T, user *core.Record, scope ...string) string {
	t.Helper()
	if len(scope) == 0 {
		scope = []string{"read", "write", "create"}
	}
	token := "ol_at_" + security.RandomStringWithAlphabet(64, "0123456789abcdef")
	testutil.Save(t, f.app, oauth.AuthenticationsCollection, map[string]any{
		"oauthClientId":        f.client.Id,
		"userId":               user.Id,
		"scope":                scope,
		"accessTokenHash":      security.SHA256(token),
		"refreshTokenHash":     security.SHA256(token + "refresh"),
		"accessTokenExpiresAt": types.NowDateTime().Add(time.Hour),
	})
	return token
}

var nextID atomic.Int64

// request is mcpRequest: a JSON-RPC request body.
func request(method string, params map[string]any) map[string]any {
	body := map[string]any{"jsonrpc": "2.0", "id": nextID.Add(1), "method": method}
	if params != nil {
		body["params"] = params
	}
	return body
}

// headers is mcpHeaders.
func headers(token string) http.Header {
	h := http.Header{}
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	h.Set("Accept", "application/json, text/event-stream")
	return h
}

func (f *fixture) send(method, path string, h http.Header, body any) *httptest.ResponseRecorder {
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range h {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func (f *fixture) post(h http.Header, body any) *httptest.ResponseRecorder {
	return f.send(http.MethodPost, "/mcp/", h, body)
}

// parse is parseMcpResponse: a JSON body, or the first data line of an
// event stream.
func parse(t *testing.T, res *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	text := res.Body.String()
	if strings.Contains(res.Header().Get("Content-Type"), "text/event-stream") {
		for _, line := range strings.Split(text, "\n") {
			if data, ok := strings.CutPrefix(line, "data: "); ok && strings.TrimSpace(data) != "" {
				text = data
				break
			}
		}
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("parse %q: %v", text, err)
	}
	return out
}

func result(t *testing.T, res *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	r, _ := parse(t, res)["result"].(map[string]any)
	if r == nil {
		t.Fatalf("no result: %s", res.Body.String())
	}
	return r
}

// toolResult is a tools/call result.
type toolResult struct {
	Result *struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	} `json:"result"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// texts are the texts of the result's content blocks.
func (r toolResult) texts() []string {
	if r.Result == nil {
		return nil
	}
	out := make([]string, len(r.Result.Content))
	for i, c := range r.Result.Content {
		out[i] = c.Text
	}
	return out
}

// list is parseMcpListContent: the items of a list tool's result.
func (r toolResult) list(t *testing.T) []map[string]any {
	t.Helper()
	texts := r.texts()
	if len(texts) == 1 && texts[0] == "[]" {
		return nil
	}
	out := make([]map[string]any, len(texts))
	for i, text := range texts {
		if err := json.Unmarshal([]byte(text), &out[i]); err != nil {
			t.Fatalf("item %q: %v", text, err)
		}
	}
	return out
}

// callTool is callMcpTool.
func (f *fixture) callTool(t *testing.T, token, name string, args map[string]any) toolResult {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	res := f.post(headers(token), request("tools/call", map[string]any{"name": name, "arguments": args}))
	var out toolResult
	text := res.Body.String()
	if i := strings.Index(text, "data: "); i >= 0 {
		text = strings.TrimSpace(strings.SplitN(text[i+len("data: "):], "\n", 2)[0])
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("tools/call %s: %v: %s", name, err, res.Body.String())
	}
	return out
}

func initialize() map[string]any {
	return request("initialize", map[string]any{
		"protocolVersion": "2025-03-26",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test-client", "version": "1.0.0"},
	})
}

// modernMeta is the per-request _meta envelope of a 2026-07-28 request.
func modernMeta(version string) map[string]any {
	return map[string]any{
		"io.modelcontextprotocol/protocolVersion":    version,
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "test-client", "version": "1.0.0"},
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}
}

func TestProtocol(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)

	t.Run("requires authentication", func(t *testing.T) {
		res := f.post(headers(""), request("tools/list", nil))
		if res.Code != http.StatusUnauthorized {
			t.Fatalf("status %d", res.Code)
		}
		challenge := res.Header().Get("WWW-Authenticate")
		for _, want := range []string{"Bearer", "resource_metadata=", "/.well-known/oauth-protected-resource/mcp", `scope="read write"`} {
			if !strings.Contains(challenge, want) {
				t.Fatalf("challenge %q lacks %q", challenge, want)
			}
		}
	})

	t.Run("rejects session tokens", func(t *testing.T) {
		res := f.post(headers(testutil.Session(t, f.app, f.user)), request("tools/list", nil))
		if res.Code < 400 {
			t.Fatalf("status %d", res.Code)
		}
	})

	t.Run("accepts API keys with any valid scope", func(t *testing.T) {
		key := "ol_api_" + security.RandomString(38)
		testutil.Save(t, f.app, "apiKeys", map[string]any{"name": "Key", "userId": f.user.Id, "hash": security.SHA256(key), "scope": []string{"read"}})
		if res := f.post(headers(key), request("tools/list", nil)); res.Code != http.StatusOK {
			t.Fatalf("status %d: %s", res.Code, res.Body.String())
		}
	})

	t.Run("405 for GET and DELETE", func(t *testing.T) {
		for _, method := range []string{http.MethodGet, http.MethodDelete} {
			res := f.send(method, "/mcp/", nil, nil)
			if res.Code != http.StatusMethodNotAllowed || res.Header().Get("Allow") != "POST" {
				t.Fatalf("%s: status %d", method, res.Code)
			}
		}
	})

	t.Run("404 below the endpoint without the app shell", func(t *testing.T) {
		for _, path := range []string{"/mcp/sse", "/mcp/message", "/mcp/manifest.json"} {
			res := f.send(http.MethodGet, path, nil, nil)
			if res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), "<title>") {
				t.Fatalf("%s: status %d", path, res.Code)
			}
		}
		if res := f.send(http.MethodPost, "/mcp/sse", headers(token), request("tools/list", nil)); res.Code != http.StatusNotFound {
			t.Fatalf("POST /mcp/sse: status %d", res.Code)
		}
	})

	t.Run("origins", func(t *testing.T) {
		for origin, want := range map[string]int{
			"https://evil.example":       http.StatusForbidden,
			"null":                       http.StatusForbidden,
			"http://app.outline.test":    http.StatusForbidden,
			"https://app.outline.test:9": http.StatusForbidden,
			appURL:                       http.StatusOK,
		} {
			h := headers(token)
			h.Set("Origin", origin)
			if res := f.post(h, request("tools/list", nil)); res.Code != want {
				t.Fatalf("%s: status %d, want %d: %s", origin, res.Code, want, res.Body.String())
			}
		}
	})

	t.Run("initialize", func(t *testing.T) {
		res := f.post(headers(token), initialize())
		if res.Code != http.StatusOK || !strings.Contains(res.Header().Get("Content-Type"), "text/event-stream") {
			t.Fatalf("status %d, type %q", res.Code, res.Header().Get("Content-Type"))
		}
		r := result(t, res)
		if r["protocolVersion"] != "2025-03-26" {
			t.Fatalf("protocolVersion %v", r["protocolVersion"])
		}
		info := r["serverInfo"].(map[string]any)
		if info["name"] != "outline" || info["title"] != "Outline" || !strings.HasPrefix(info["websiteUrl"].(string), "http") {
			t.Fatalf("serverInfo %v", info)
		}
		icons := info["icons"].([]any)
		if len(icons) != 2 || !strings.HasSuffix(icons[0].(map[string]any)["src"].(string), "/images/icon-192.png") ||
			!strings.HasSuffix(icons[1].(map[string]any)["src"].(string), "/images/icon-512.png") {
			t.Fatalf("icons %v", icons)
		}
		caps := r["capabilities"].(map[string]any)
		if caps["resources"] == nil || caps["tools"] == nil {
			t.Fatalf("capabilities %v", caps)
		}
		if ext := caps["extensions"].(map[string]any)["io.modelcontextprotocol/skills"]; ext == nil {
			t.Fatalf("no skills extension: %v", caps)
		}
		if !strings.HasPrefix(r["instructions"].(string), "Document markdown content") {
			t.Fatalf("instructions %v", r["instructions"])
		}
	})

	t.Run("unknown versions negotiate the latest", func(t *testing.T) {
		body := initialize()
		body["params"].(map[string]any)["protocolVersion"] = "1999-01-01"
		if v := result(t, f.post(headers(token), body))["protocolVersion"]; v != "2025-11-25" {
			t.Fatalf("protocolVersion %v", v)
		}
	})

	t.Run("202 for notifications", func(t *testing.T) {
		res := f.post(headers(token), map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
		if res.Code != http.StatusAccepted {
			t.Fatalf("status %d", res.Code)
		}
	})

	t.Run("legacy requests need both accept types", func(t *testing.T) {
		h := headers(token)
		h.Set("Accept", "application/json")
		if res := f.post(h, request("tools/list", nil)); res.Code != http.StatusNotAcceptable {
			t.Fatalf("status %d", res.Code)
		}
	})

	t.Run("unknown methods", func(t *testing.T) {
		err := parse(t, f.post(headers(token), request("prompts/list", nil)))["error"].(map[string]any)
		if err["code"] != float64(-32601) {
			t.Fatalf("error %v", err)
		}
	})

	t.Run("sets the MCP flag", func(t *testing.T) {
		user := testutil.User(t, f.app, f.team, "flag@acme.test", "member")
		user.Set("flags", map[string]int{"inviteSent": 2})
		if err := f.app.Save(user); err != nil {
			t.Fatal(err)
		}
		tok := f.token(t, user)
		for range 2 {
			if res := f.post(headers(tok), request("tools/list", nil)); res.Code != http.StatusOK {
				t.Fatalf("status %d", res.Code)
			}
			fresh, _ := f.app.FindRecordById("users", user.Id)
			var flags map[string]int
			_ = fresh.UnmarshalJSONField("flags", &flags)
			if flags["mcp"] != 1 || flags["inviteSent"] != 2 {
				t.Fatalf("flags %v", flags)
			}
		}
	})

	t.Run("sets every annotation hint on every tool", func(t *testing.T) {
		tools := result(t, f.post(headers(token), request("tools/list", nil)))["tools"].([]any)
		if len(tools) == 0 {
			t.Fatal("no tools")
		}
		for _, raw := range tools {
			tool := raw.(map[string]any)
			name := tool["name"].(string)
			if tool["title"] == "" {
				t.Fatalf("%s has no title", name)
			}
			a := tool["annotations"].(map[string]any)
			for _, hint := range []string{"destructiveHint", "idempotentHint", "openWorldHint", "readOnlyHint"} {
				if _, ok := a[hint].(bool); !ok {
					t.Fatalf("%s: %s is not set", name, hint)
				}
			}
			if a["openWorldHint"] != (name == "create_document") {
				t.Fatalf("%s: openWorldHint %v", name, a["openWorldHint"])
			}
			if a["readOnlyHint"] == true && a["destructiveHint"] == true {
				t.Fatalf("%s is read only and destructive", name)
			}
			for _, prefix := range []string{"delete_", "update_", "move_"} {
				if strings.HasPrefix(name, prefix) && a["destructiveHint"] != true {
					t.Fatalf("%s is not destructive", name)
				}
			}
		}
	})

	t.Run("rejects tool arguments with too many elements", func(t *testing.T) {
		extra := make([]any, 1001)
		for i := range extra {
			extra[i] = i
		}
		res := f.callTool(t, token, "list_users", map[string]any{"extra": extra})
		if !res.Result.IsError || !strings.Contains(res.texts()[0], "more than the maximum of 1000 elements") {
			t.Fatalf("result %v", res.texts())
		}
	})

	t.Run("reports invalid arguments as tool errors", func(t *testing.T) {
		res := f.callTool(t, token, "list_users", map[string]any{"limit": 500, "role": "owner"})
		want := `Input validation error: Invalid arguments for tool list_users: role: Invalid option: expected one of "admin"|"member"|"viewer"|"guest", limit: Too big: expected number to be <=100`
		if !res.Result.IsError || res.texts()[0] != want {
			t.Fatalf("result %v", res.texts())
		}
	})
}

// TestRateLimit checks that requests count against their address and their
// credential, as with the rateLimiter middleware: neither a new token nor a
// new address starts a fresh allowance.
func TestRateLimit(t *testing.T) {
	notification := map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}

	t.Run("a new token does not reset the address", func(t *testing.T) {
		f := setup(t)
		for i := range 1000 {
			if res := f.post(headers("ol_api_"+security.RandomString(38)), notification); res.Code != http.StatusUnauthorized {
				t.Fatalf("request %d: status %d", i, res.Code)
			}
		}
		if res := f.post(headers("ol_api_"+security.RandomString(38)), notification); res.Code != http.StatusTooManyRequests {
			t.Fatalf("status %d", res.Code)
		}

		// As in Node, whose limit is per path, the endpoint's other methods
		// count against it too, but the paths below it do not.
		if res := f.send(http.MethodGet, "/mcp/", nil, nil); res.Code != http.StatusTooManyRequests {
			t.Fatalf("GET: status %d", res.Code)
		}
		if res := f.send(http.MethodGet, "/mcp/other", nil, nil); res.Code != http.StatusNotFound {
			t.Fatalf("GET below the endpoint: status %d", res.Code)
		}
	})

	t.Run("a new address does not reset the credential", func(t *testing.T) {
		f := setup(t)
		token := f.token(t, f.user)
		body, _ := json.Marshal(notification)
		send := func(i int) int {
			req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
			req.RemoteAddr = fmt.Sprintf("10.0.%d.%d:1234", i/256, i%256)
			req.Header = headers(token)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)
			return rec.Code
		}
		for i := range 1000 {
			if code := send(i); code != http.StatusAccepted {
				t.Fatalf("request %d: status %d", i, code)
			}
		}
		if code := send(1000); code != http.StatusTooManyRequests {
			t.Fatalf("status %d", code)
		}
	})
}

func TestMCPPreference(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	f.team.Set("preferences", map[string]any{"mcp": false})
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	if res := f.post(headers(token), request("tools/list", nil)); res.Code != http.StatusNotFound {
		t.Fatalf("status %d", res.Code)
	}
}

func TestTeamOrigins(t *testing.T) {
	f := setupWith(t, auth.Config{URL: appURL, CloudHosted: true})
	token := f.token(t, f.user)
	other := testutil.Save(t, f.app, "teams", map[string]any{"name": "Other", "subdomain": "other"})

	check := func(origin string, want int) {
		t.Helper()
		h := headers(token)
		h.Set("Origin", origin)
		if res := f.post(h, request("tools/list", nil)); res.Code != want {
			t.Fatalf("%s: status %d, want %d", origin, res.Code, want)
		}
	}

	f.team.Set("subdomain", "acme")
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	check(auth.TeamURL(auth.Config{URL: appURL, CloudHosted: true}, f.team), http.StatusOK)
	check(auth.TeamURL(auth.Config{URL: appURL, CloudHosted: true}, other), http.StatusForbidden)

	f.team.Set("domain", "docs.acme.example.com")
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	check("https://docs.acme.example.com", http.StatusOK)
}

func TestModernProtocol(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	modern := func(method, name string) http.Header {
		h := headers(token)
		h.Set("MCP-Protocol-Version", "2026-07-28")
		h.Set("Mcp-Method", method)
		if name != "" {
			h.Set("Mcp-Name", name)
		}
		return h
	}

	t.Run("calls a tool", func(t *testing.T) {
		res := f.post(modern("tools/call", "list_users"), request("tools/call", map[string]any{
			"name": "list_users", "arguments": map[string]any{}, "_meta": modernMeta("2026-07-28"),
		}))
		if res.Code != http.StatusOK || !strings.Contains(res.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("status %d, type %q", res.Code, res.Header().Get("Content-Type"))
		}
		r := result(t, res)
		if r["resultType"] != "complete" || !strings.Contains(res.Body.String(), f.user.Id) {
			t.Fatalf("result %s", res.Body.String())
		}
		if r["_meta"].(map[string]any)["io.modelcontextprotocol/serverInfo"] == nil {
			t.Fatalf("no serverInfo: %v", r)
		}
	})

	t.Run("completes subscriptions/listen at once", func(t *testing.T) {
		body := request("subscriptions/listen", map[string]any{
			"notifications": map[string]any{"toolsListChanged": true, "resourcesListChanged": true},
			"_meta":         modernMeta("2026-07-28"),
		})
		res := f.post(modern("subscriptions/listen", ""), body)
		text := res.Body.String()
		if res.Code != http.StatusOK || !strings.Contains(text, `"resultType":"complete"`) || !strings.Contains(text, `"id":`+jsonNumber(body["id"])) {
			t.Fatalf("status %d: %s", res.Code, text)
		}
	})

	t.Run("lists tools with cache fields", func(t *testing.T) {
		r := result(t, f.post(modern("tools/list", ""), request("tools/list", map[string]any{"_meta": modernMeta("2026-07-28")})))
		if r["ttlMs"] != float64(0) || r["cacheScope"] != "private" {
			t.Fatalf("result %v", r)
		}
	})

	t.Run("discovers versions", func(t *testing.T) {
		r := result(t, f.post(modern("server/discover", ""), request("server/discover", map[string]any{"_meta": modernMeta("2026-07-28")})))
		if v := r["supportedVersions"].([]any); len(v) != 1 || v[0] != "2026-07-28" {
			t.Fatalf("result %v", r)
		}
	})

	t.Run("rejects mismatched headers", func(t *testing.T) {
		body := request("tools/call", map[string]any{"name": "list_users", "arguments": map[string]any{}, "_meta": modernMeta("2026-07-28")})
		res := f.post(modern("tools/call", "fetch"), body)
		err := parse(t, res)["error"].(map[string]any)
		if res.Code != http.StatusBadRequest || err["code"] != float64(-32020) {
			t.Fatalf("status %d: %v", res.Code, err)
		}
		res = f.post(modern("tools/list", ""), body)
		if res.Code != http.StatusBadRequest {
			t.Fatalf("method mismatch: status %d", res.Code)
		}
	})

	t.Run("rejects unsupported versions", func(t *testing.T) {
		h := modern("tools/list", "")
		h.Set("MCP-Protocol-Version", "2027-01-01")
		res := f.post(h, request("tools/list", map[string]any{"_meta": modernMeta("2027-01-01")}))
		err := parse(t, res)["error"].(map[string]any)
		if res.Code != http.StatusBadRequest || err["code"] != float64(-32022) {
			t.Fatalf("status %d: %v", res.Code, err)
		}
	})

	t.Run("initialize is not a method", func(t *testing.T) {
		body := initialize()
		body["params"].(map[string]any)["_meta"] = modernMeta("2026-07-28")
		if res := f.post(modern("initialize", ""), body); res.Code != http.StatusNotFound {
			t.Fatalf("status %d: %s", res.Code, res.Body.String())
		}
	})
}

func jsonNumber(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestResources(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)

	resources := result(t, f.post(headers(token), request("resources/list", nil)))["resources"].([]any)
	found := false
	for _, r := range resources {
		r := r.(map[string]any)
		if r["uri"] == "outline://icons" {
			found = r["mimeType"] == "application/json"
		}
	}
	if !found {
		t.Fatalf("no icons resource: %v", resources)
	}

	contents := result(t, f.post(headers(token), request("resources/read", map[string]any{"uri": "outline://icons"})))["contents"].([]any)
	c := contents[0].(map[string]any)
	var names []string
	if err := json.Unmarshal([]byte(c["text"].(string)), &names); err != nil || len(names) != len(mcp.IconNames) || c["mimeType"] != "application/json" {
		t.Fatalf("contents %v", c)
	}

	err := parse(t, f.post(headers(token), request("resources/read", map[string]any{"uri": "outline://unknown"})))["error"].(map[string]any)
	if err["code"] != float64(-32602) {
		t.Fatalf("error %v", err)
	}
}

func TestSkills(t *testing.T) {
	f := setup(t)
	token := f.token(t, f.user)
	const uri = "skill://outline/find-and-cite/SKILL.md"

	listed := result(t, f.post(headers(token), request("skills/list", nil)))
	if listed["resultType"] != "complete" || listed["ttlMs"].(float64) <= 0 || listed["cacheScope"] != "public" {
		t.Fatalf("result %v", listed)
	}
	var entry map[string]any
	for _, s := range listed["skills"].([]any) {
		s := s.(map[string]any)
		if s["uri"] != uri {
			continue
		}
		if s["frontmatter"].(map[string]any)["name"] != "find-and-cite" || s["frontmatter"].(map[string]any)["description"] == "" {
			t.Fatalf("skill %v", s)
		}
		for _, r := range s["resources"].([]any) {
			if r.(map[string]any)["uri"] == uri {
				entry = r.(map[string]any)
			}
		}
	}
	if entry == nil {
		t.Fatalf("no %s in %v", uri, listed)
	}

	contents := result(t, f.post(headers(token), request("resources/read", map[string]any{"uri": uri})))["contents"].([]any)
	c := contents[0].(map[string]any)
	text := c["text"].(string)
	sum := sha256.Sum256([]byte(text))
	if c["mimeType"] != "text/markdown" || float64(len(text)) != entry["size"] || "sha256:"+hex.EncodeToString(sum[:]) != entry["digest"] {
		t.Fatalf("content %v does not match %v", c["mimeType"], entry)
	}

	got := result(t, f.post(headers(token), request("skills/get", map[string]any{"uri": uri})))
	if got["resultType"] != "complete" || got["skill"].(map[string]any)["uri"] != uri {
		t.Fatalf("result %v", got)
	}

	missing := parse(t, f.post(headers(token), request("skills/get", map[string]any{"uri": "skill://outline/unknown/SKILL.md"})))
	if missing["error"].(map[string]any)["code"] != float64(-32602) {
		t.Fatalf("result %v", missing)
	}
}

func TestScopes(t *testing.T) {
	f := setup(t)
	call := func(scope ...string) toolResult {
		return f.callTool(t, f.token(t, f.user, scope...), "list_users", nil)
	}
	if res := call("read"); res.Error != nil || res.Result.IsError || len(res.list(t)) == 0 {
		t.Fatalf("read: %+v", res)
	}
	if res := call("documents:read"); res.Error == nil || res.Error.Code != -32602 {
		t.Fatalf("documents:read: %+v", res)
	}
	if res := call("write"); res.Error != nil || res.Result.IsError {
		t.Fatalf("write: %+v", res)
	}
}
