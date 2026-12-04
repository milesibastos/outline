package auth_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
)

// fakeAPI is an OAuth2 provider that signs in anyone and answers its API
// endpoints with the responses a test sets, for a valid token only.
type fakeAPI struct {
	*httptest.Server
	mu        sync.Mutex
	responses map[string]any
	idToken   map[string]any
	// authorize is the query of the last sign-in page request.
	authorize url.Values
}

func newFakeAPI(t *testing.T) *fakeAPI {
	f := &fakeAPI{responses: map[string]any{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/authorize":
			q := r.URL.Query()
			f.authorize = q
			redirect, _ := url.Parse(q.Get("redirect_uri"))
			rq := redirect.Query()
			rq.Set("code", "code-1")
			rq.Set("state", q.Get("state"))
			redirect.RawQuery = rq.Encode()
			http.Redirect(w, r, redirect.String(), http.StatusFound)
		case "/token":
			res := map[string]any{"access_token": "token-1", "token_type": "Bearer", "expires_in": 3600, "refresh_token": "refresh-1"}
			if f.idToken != nil {
				claims, _ := json.Marshal(f.idToken)
				res["id_token"] = "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(claims) + "."
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(res)
		default:
			response, ok := f.responses[r.URL.Path]
			if !ok || r.Header.Get("Authorization") != "Bearer token-1" {
				http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(response)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeAPI) set(path string, response any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.responses[path] = response
}

// configure points a provider at the fake.
func (f *fakeAPI) configure(t *testing.T, e *env, name, userInfoPath string, extra map[string]any) {
	t.Helper()
	if err := auth.ConfigureProviders(e.app, []core.OAuth2ProviderConfig{{
		Name:         name,
		ClientId:     "outline",
		ClientSecret: "secret",
		AuthURL:      f.URL + "/authorize",
		TokenURL:     f.URL + "/token",
		UserInfoURL:  f.URL + userInfoPath,
		Extra:        extra,
	}}); err != nil {
		t.Fatal(err)
	}
}

// signInWith runs a sign-in with the named provider and returns where the
// app sent the browser afterwards.
func (b *browser) signInWith(name string) string {
	b.env.t.Helper()
	return b.follow(b.url("/auth/" + name))
}

func onlyRecord(t *testing.T, app core.App, collection string, where dbx.Expression) *core.Record {
	t.Helper()
	records, err := app.FindAllRecords(collection, where)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("expected one %s record, got %d", collection, len(records))
	}
	return records[0]
}

func TestSlackSignIn(t *testing.T) {
	e := setup(t, auth.Config{})
	slack := newFakeAPI(t)
	slack.configure(t, e, "slack", "/users.identity", nil)
	slack.set("/users.identity", map[string]any{
		"ok":   true,
		"user": map[string]any{"id": "U1", "name": "Ada", "email": "ada@acme.com", "image_192": "https://slack.test/ada.png"},
		"team": map[string]any{"id": "T1", "name": "Acme", "domain": "acme-hq", "image_230": "https://slack.test/acme.png"},
	})

	b := e.browser()
	if loc := b.signInWith("slack"); loc != "/home" {
		t.Fatalf("expected /home, got %q", loc)
	}
	if scope := slack.authorize.Get("scope"); scope != "identity.email identity.basic identity.avatar identity.team" {
		t.Fatalf("unexpected scopes %q", scope)
	}

	team := onlyRecord(t, e.app, "teams", nil)
	if team.GetString("name") != "Acme" || team.GetString("subdomain") != "acme-hq" || team.GetString("avatarUrl") != "https://slack.test/acme.png" {
		t.Fatalf("unexpected workspace: %v", team.PublicExport())
	}
	provider := onlyRecord(t, e.app, "authentication_providers", dbx.HashExp{"name": "slack"})
	if provider.GetString("providerId") != "T1" {
		t.Fatalf("expected the Slack team id, got %q", provider.GetString("providerId"))
	}
	if _, data := b.info(); field(data, "user", "email") != "ada@acme.com" || field(data, "user", "avatarUrl") != "https://slack.test/ada.png" {
		t.Fatalf("unexpected user: %v", data["user"])
	}
	authn := onlyRecord(t, e.app, "user_authentications", dbx.HashExp{"providerId": "U1"})
	if authn.GetString("accessToken") != "token-1" {
		t.Fatalf("expected the access token to be kept, got %q", authn.GetString("accessToken"))
	}

	// A Slack error is a failed sign-in.
	slack.set("/users.identity", map[string]any{"ok": false, "error": "invalid_auth"})
	if loc := e.browser().signInWith("slack"); loc != "/?notice=auth-error&description=Failed+to+fetch+the+OAuth2+user" {
		t.Fatalf("expected an auth error, got %q", loc)
	}

	// A profile without the Slack workspace is refused.
	slack.set("/users.identity", map[string]any{
		"ok":   true,
		"user": map[string]any{"id": "U9", "name": "Eve", "email": "eve@acme.com"},
	})
	if loc := e.browser().signInWith("slack"); loc != "/?notice=invalid-authentication" {
		t.Fatalf("expected invalid-authentication, got %q", loc)
	}
}

func TestSlackSignInFromSecondSlackWorkspace(t *testing.T) {
	e := setup(t, auth.Config{})
	slack := func(team, user string) auth.Profile {
		return auth.Profile{
			Provider: "slack", ProviderDisplayName: "Slack", ProviderID: team, Subject: user,
			Email: "ada@acme.com", EmailVerified: true, Name: "Ada", Domain: "acme.com", Subdomain: "acme", TeamName: "Acme",
		}
	}
	first, err := auth.Provision(e.app, auth.Config{}, nil, "", slack("T1", "U1"), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	// Slack user ids are per Slack workspace, so the same person signs in
	// with another id. The account keeps its first Slack identity.
	for range 2 {
		second, err := auth.Provision(e.app, auth.Config{}, nil, first.Team.Id, slack("T2", "U2"), "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		if second.Account.Id != first.Account.Id || second.User.Id != first.User.Id {
			t.Fatalf("expected the same account and user")
		}
	}
	if n := count(t, e.app, core.CollectionNameExternalAuths, dbx.HashExp{"recordRef": first.Account.Id, "provider": "slack"}); n != 1 {
		t.Fatalf("expected one linked Slack identity, got %d", n)
	}
	if n := count(t, e.app, "user_authentications", dbx.HashExp{"userId": first.User.Id}); n != 2 {
		t.Fatalf("expected both Slack identities on the user, got %d", n)
	}

	// In another workspace, the account found by email is used too.
	cloud := auth.Config{CloudHosted: true}
	other := slack("T3", "U3")
	other.Subdomain = "other"
	third, err := auth.Provision(e.app, cloud, nil, "", other, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if third.Account.Id != first.Account.Id || third.Team.Id == first.Team.Id {
		t.Fatalf("expected the same account in a new workspace")
	}
}

func TestAzureSignIn(t *testing.T) {
	e := setup(t, auth.Config{})
	azure := newFakeAPI(t)
	azure.configure(t, e, "azure", "/v1.0/me", nil)
	azure.idToken = map[string]any{"oid": "oid-1", "tid": "tenant-1", "name": "Ada Lovelace"}
	azure.set("/v1.0/me", map[string]any{"id": "oid-1", "displayName": "Ada", "mail": "ada@contoso.com", "userPrincipalName": "ada@contoso.com"})
	azure.set("/v1.0/organization", map[string]any{"value": []any{map[string]any{"displayName": "Contoso"}}})

	b := e.browser()
	if loc := b.signInWith("azure"); loc != "/home" {
		t.Fatalf("expected /home, got %q", loc)
	}
	if azure.authorize.Get("prompt") != "select_account" || !strings.Contains(azure.authorize.Get("scope"), "openid") {
		t.Fatalf("unexpected sign-in page parameters: %v", azure.authorize)
	}
	team := onlyRecord(t, e.app, "teams", nil)
	if team.GetString("name") != "Contoso" || team.GetString("subdomain") != "contoso" {
		t.Fatalf("unexpected workspace: %v", team.PublicExport())
	}
	if provider := onlyRecord(t, e.app, "authentication_providers", dbx.HashExp{"name": "azure"}); provider.GetString("providerId") != "tenant-1" {
		t.Fatalf("expected the tenant id, got %q", provider.GetString("providerId"))
	}
	onlyRecord(t, e.app, "user_authentications", dbx.HashExp{"providerId": "oid-1"})
	if _, data := b.info(); field(data, "user", "name") != "Ada Lovelace" || field(data, "user", "email") != "ada@contoso.com" {
		t.Fatalf("unexpected user: %v", data["user"])
	}

	// The UPN matched the email, so it is verified and the account has it.
	account := onlyRecord(t, e.app, auth.AccountsCollection, nil)
	if account.Email() != "ada@contoso.com" {
		t.Fatalf("expected a verified email on the account, got %q", account.Email())
	}

	// A personal Microsoft account has no organization.
	azure.set("/v1.0/organization", map[string]any{"value": []any{}})
	if loc := e.browser().signInWith("azure"); loc != "/?notice=graph-error" {
		t.Fatalf("expected a Graph error, got %q", loc)
	}
}

func TestAzureEmailMatchFromAnotherTenant(t *testing.T) {
	e := setup(t, auth.Config{})
	cloud := auth.Config{CloudHosted: true}
	azure := func(tenant, oid, email string) auth.Profile {
		return auth.Profile{
			Provider: "azure", ProviderDisplayName: "Microsoft", ProviderID: tenant, Subject: oid,
			Email: email, EmailVerified: true, Name: "Ada", Domain: emailDomainOf(email), Subdomain: "contoso", TeamName: "Contoso",
		}
	}
	first, err := auth.Provision(e.app, cloud, nil, "", azure("tenant-1", "oid-1", "ada@contoso.com"), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	users, _ := e.app.FindCollectionByNameOrId("users")
	invite := core.NewRecord(users)
	invite.Load(map[string]any{"teamId": first.Team.Id, "email": "bob@fabrikam.com", "name": "Bob", "role": "member"})
	if err := e.app.Save(invite); err != nil {
		t.Fatal(err)
	}

	// As in the plugin, an invited person from another tenant signs in to
	// their user by email.
	result, err := auth.Provision(e.app, cloud, nil, first.Team.Id, azure("tenant-2", "oid-2", "bob@fabrikam.com"), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if result.User.Id != invite.Id {
		t.Fatalf("expected the invited user, got %s", result.User.Id)
	}

	// Without a matching user it is still refused.
	if _, err := auth.Provision(e.app, cloud, nil, first.Team.Id, azure("tenant-2", "oid-3", "eve@fabrikam.com"), "127.0.0.1"); err == nil {
		t.Fatal("expected a person from another tenant without a user to be refused")
	}
}

func emailDomainOf(email string) string {
	return email[strings.LastIndex(email, "@")+1:]
}

func TestAzureEmailVerification(t *testing.T) {
	e := setup(t, auth.Config{})
	azure := newFakeAPI(t)
	azure.configure(t, e, "azure", "/v1.0/me", nil)
	azure.set("/v1.0/organization", map[string]any{"value": []any{map[string]any{"displayName": "Contoso"}}})

	// Graph's mail is editable and the UPN differs, so the email is not
	// verified without an id_token claim.
	azure.set("/v1.0/me", map[string]any{"id": "oid-2", "displayName": "Bob", "mail": "bob@contoso.com", "userPrincipalName": "bob_contoso.com#EXT#@tenant.onmicrosoft.com"})
	azure.idToken = map[string]any{"oid": "oid-2", "tid": "tenant-1", "name": "Bob"}

	e.browser().signInWith("azure")
	if account := onlyRecord(t, e.app, auth.AccountsCollection, nil); account.Email() != "" {
		t.Fatalf("expected an unverified email to stay off the account, got %q", account.Email())
	}

	// xms_edov verifies the token's email.
	azure.idToken = map[string]any{"oid": "oid-3", "tid": "tenant-1", "name": "Cy", "email": "cy@contoso.com", "xms_edov": true}
	azure.set("/v1.0/me", map[string]any{"id": "oid-3", "displayName": "Cy", "userPrincipalName": "cy_x#EXT#@tenant.onmicrosoft.com"})
	e.browser().signInWith("azure")
	if n := count(t, e.app, auth.AccountsCollection, dbx.HashExp{"email": "cy@contoso.com", "verified": true}); n != 1 {
		t.Fatalf("expected a verified account for cy, got %d", n)
	}
}

func TestDiscordSignIn(t *testing.T) {
	e := setup(t, auth.Config{})
	discord := newFakeAPI(t)
	discord.configure(t, e, "discord", "/api/users/@me", map[string]any{"serverId": "G1", "serverRoles": "R1, R2"})
	discord.set("/api/users/@me", map[string]any{"id": "d1", "username": "ada", "global_name": "Ada G", "email": "ada@acme.com", "verified": true, "avatar": "av"})
	discord.set("/api/users/@me/guilds", []any{map[string]any{"id": "G0", "name": "Other"}, map[string]any{"id": "G1", "name": "Acme Guild", "icon": "a_icon"}})
	discord.set("/api/users/@me/guilds/G1/member", map[string]any{"nick": "Countess", "avatar": "gav", "roles": []string{"R2"}})

	b := e.browser()
	if loc := b.signInWith("discord"); loc != "/home" {
		t.Fatalf("expected /home, got %q", loc)
	}
	if discord.authorize.Get("scope") != "identify email guilds guilds.members.read" || discord.authorize.Get("prompt") != "none" {
		t.Fatalf("unexpected sign-in page parameters: %v", discord.authorize)
	}
	team := onlyRecord(t, e.app, "teams", nil)
	if team.GetString("name") != "Acme Guild" || team.GetString("subdomain") != "acme-guild" ||
		team.GetString("avatarUrl") != "https://cdn.discordapp.com/icons/G1/a_icon.gif" {
		t.Fatalf("unexpected workspace: %v", team.PublicExport())
	}
	if provider := onlyRecord(t, e.app, "authentication_providers", dbx.HashExp{"name": "discord"}); provider.GetString("providerId") != "G1" {
		t.Fatalf("expected the server id, got %q", provider.GetString("providerId"))
	}
	if _, data := b.info(); field(data, "user", "name") != "Countess" ||
		field(data, "user", "avatarUrl") != "https://cdn.discordapp.com/guilds/G1/users/d1/avatars/gav.png" {
		t.Fatalf("unexpected user: %v", data["user"])
	}

	// Without one of the roles, or outside the server, sign-in is refused.
	discord.set("/api/users/@me/guilds/G1/member", map[string]any{"roles": []string{"R3"}})
	if loc := e.browser().signInWith("discord"); loc != "/?notice=discord-guild-role-error" {
		t.Fatalf("expected a role error, got %q", loc)
	}
	discord.set("/api/users/@me/guilds", []any{})
	if loc := e.browser().signInWith("discord"); loc != "/?notice=discord-guild-error" {
		t.Fatalf("expected a server error, got %q", loc)
	}
}

func TestDiscordSignInWithoutServer(t *testing.T) {
	e := setup(t, auth.Config{})
	discord := newFakeAPI(t)
	discord.configure(t, e, "discord", "/api/users/@me", nil)
	discord.set("/api/users/@me", map[string]any{"id": "d1", "username": "ada", "global_name": "Ada G", "email": "ada@acme.com", "verified": true})

	b := e.browser()
	if loc := b.signInWith("discord"); loc != "/home" {
		t.Fatalf("expected /home, got %q", loc)
	}
	if discord.authorize.Get("scope") != "identify email" {
		t.Fatalf("unexpected scopes %q", discord.authorize.Get("scope"))
	}
	team := onlyRecord(t, e.app, "teams", nil)
	if team.GetString("subdomain") != "acme" {
		t.Fatalf("expected the email domain's subdomain, got %q", team.GetString("subdomain"))
	}
	if _, data := b.info(); field(data, "user", "name") != "ada" {
		t.Fatalf("expected the username, got %v", data["user"])
	}
}

func TestDiscordServerSettingThatIsNotAString(t *testing.T) {
	e := setup(t, auth.Config{})
	discord := newFakeAPI(t)
	discord.configure(t, e, "discord", "/api/users/@me", map[string]any{"serverId": 123456789012345678})
	discord.set("/api/users/@me", map[string]any{"id": "d1", "username": "ada", "email": "ada@acme.com", "verified": true})
	discord.set("/api/users/@me/guilds", []any{map[string]any{"id": "G0", "name": "Other"}})

	// The setting is not skipped: the person is not in the server, so the
	// sign-in is refused.
	if loc := e.browser().signInWith("discord"); loc != "/?notice=discord-guild-error" {
		t.Fatalf("expected a server error, got %q", loc)
	}
	if n := count(t, e.app, "teams", nil); n != 0 {
		t.Fatalf("expected no workspace, got %d", n)
	}
}

func TestProvidersFromEnv(t *testing.T) {
	env := map[string]string{
		"SLACK_KEY":             "slack-id",
		"SLACK_SECRET":          "slack-secret",
		"AZURE_CLIENT_ID":       "azure-id",
		"AZURE_CLIENT_SECRET":   "azure-secret",
		"AZURE_TENANT_ID":       "tenant-1",
		"DISCORD_CLIENT_ID":     "discord-id",
		"DISCORD_CLIENT_SECRET": "discord-secret",
		"DISCORD_SERVER_ID":     "G1",
		"DISCORD_SERVER_ROLES":  "R1,R2",
	}
	configs := map[string]core.OAuth2ProviderConfig{}
	for _, c := range auth.ProvidersFromEnv(func(key string) string { return env[key] }) {
		if err := c.Validate(); err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		configs[c.Name] = c
	}
	if c := configs["slack"]; c.ClientId != "slack-id" || c.ClientSecret != "slack-secret" {
		t.Fatalf("unexpected slack config: %+v", c)
	}
	if c := configs["azure"]; c.AuthURL != "https://login.microsoftonline.com/tenant-1/oauth2/v2.0/authorize" {
		t.Fatalf("unexpected azure config: %+v", c)
	}
	if c := configs["discord"]; c.Extra["serverId"] != "G1" || c.Extra["serverRoles"] != "R1,R2" {
		t.Fatalf("unexpected discord config: %+v", c)
	}
}
