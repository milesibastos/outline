package auth_test

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/groupsync"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/vault"
)

// These tests port server/queues/tasks/ValidateSSOAccessTask.test.ts, the
// SSO check of #auth.info in server/routes/api/auth/auth.test.ts and the
// group sync cases of server/commands/accountProvisioner.test.ts, and cover
// the token refresh of UserAuthentication.validateAccess.

type ssoEnv struct {
	*env
	queue *signInQueue
	b     *browser
	user  *core.Record
}

// setupSSO signs Ada in through the fake IdP, with refresh as the refresh
// token it hands out.
func setupSSO(t *testing.T, refresh string) *ssoEnv {
	t.Helper()
	q := &signInQueue{}
	e := &ssoEnv{env: setupWithQueue(t, auth.Config{}, q), queue: q}
	e.idp.refresh = refresh
	e.b = e.browser()
	e.b.signIn(ada)
	e.user = onlyRecord(t, e.app, "users", nil)
	return e
}

func (e *ssoEnv) authentication() *core.Record {
	e.t.Helper()
	return onlyRecord(e.t, e.app, "user_authentications", dbx.HashExp{"userId": e.user.Id})
}

// set saves fields on the user's authentication.
func (e *ssoEnv) set(fields map[string]any) {
	e.t.Helper()
	a := e.authentication()
	a.Load(fields)
	if err := e.app.Save(a); err != nil {
		e.t.Fatal(err)
	}
}

// enableGroupSync turns group sync on for the workspace's provider.
func (e *ssoEnv) enableGroupSync() {
	e.t.Helper()
	provider := onlyRecord(e.t, e.app, "authentication_providers", nil)
	testutil.Set(e.t, e.app, provider, "settings", map[string]any{"groupSyncEnabled": true})
}

func (e *ssoEnv) validate() error {
	return auth.ValidateSSOAccess(context.Background(), e.app, auth.Config{}, e.queue, e.user.Id)
}

// failIdP makes a path of the fake IdP answer with status.
func (e *ssoEnv) failIdP(path string, status int) {
	e.idp.mu.Lock()
	e.idp.fail = map[string]int{path: status}
	e.idp.mu.Unlock()
}

func ago(d time.Duration) types.DateTime { return types.NowDateTime().Add(-d) }

func (e *ssoEnv) groupSyncs() []any { return e.queue.Jobs.Named(groupsync.Task) }

func TestValidateSSOAccessSchedulesGroupSyncAfterFreshValidation(t *testing.T) {
	e := setupSSO(t, "")

	// No group sync is queued while it is off for the provider.
	e.set(map[string]any{"lastValidatedAt": ago(10 * time.Minute)})
	if err := e.validate(); err != nil {
		t.Fatal(err)
	}
	if got := e.groupSyncs(); len(got) != 0 {
		t.Fatalf("scheduled %v with group sync off", got)
	}

	e.enableGroupSync()
	e.set(map[string]any{"lastValidatedAt": ago(10 * time.Minute)})
	if err := e.validate(); err != nil {
		t.Fatal(err)
	}
	a := e.authentication()
	want := []any{groupsync.Props{UserAuthenticationID: a.Id}}
	if got := e.groupSyncs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("scheduled %v, want %v", got, want)
	}
	if time.Since(a.GetDateTime("lastValidatedAt").Time()) > time.Minute {
		t.Fatalf("lastValidatedAt not updated: %v", a.GetDateTime("lastValidatedAt"))
	}
}

func TestValidateSSOAccessSkipsRecentValidation(t *testing.T) {
	e := setupSSO(t, "")
	// The provider would refuse, but signing in just validated the token.
	e.failIdP("/userinfo", http.StatusUnauthorized)

	if err := e.validate(); err != nil {
		t.Fatal(err)
	}
	if got := e.groupSyncs(); len(got) != 0 {
		t.Fatalf("scheduled %v", got)
	}
	if status, _ := e.b.info(); status != http.StatusOK {
		t.Fatalf("auth.info: %d", status)
	}
}

func TestValidateSSOAccessRevokesSessions(t *testing.T) {
	e := setupSSO(t, "")
	e.set(map[string]any{"lastValidatedAt": ago(10 * time.Minute)})
	jwtSecret := e.user.GetString("jwtSecret")
	e.failIdP("/userinfo", http.StatusUnauthorized)

	if err := e.validate(); err != nil {
		t.Fatal(err)
	}
	user, err := e.app.FindRecordById("users", e.user.Id)
	if err != nil {
		t.Fatal(err)
	}
	if user.GetString("jwtSecret") == jwtSecret {
		t.Fatal("jwtSecret was not rotated")
	}
	if status, _ := e.b.info(); status != http.StatusUnauthorized {
		t.Fatalf("auth.info with a revoked session: %d", status)
	}
	signouts := e.queue.Events.Named("users.signout")
	if len(signouts) != 1 {
		t.Fatalf("%d users.signout events", len(signouts))
	}
	ev := signouts[0]
	if ev.UserID != user.Id || ev.ActorID != user.Id || ev.TeamID != user.GetString("teamId") ||
		ev.Data["name"] != "Ada" || ev.Data["reason"] != "sso_revoked" {
		t.Fatalf("users.signout %+v", ev)
	}
	if got := e.groupSyncs(); len(got) != 0 {
		t.Fatalf("scheduled %v", got)
	}
}

func TestValidateSSOAccessRetriesProviderOutages(t *testing.T) {
	e := setupSSO(t, "")
	e.set(map[string]any{"lastValidatedAt": ago(10 * time.Minute)})
	e.failIdP("/userinfo", http.StatusServiceUnavailable)

	if err := e.validate(); err == nil {
		t.Fatal("expected an error to retry")
	}
	if status, _ := e.b.info(); status != http.StatusOK {
		t.Fatalf("auth.info: %d", status)
	}
	if e.queue.Events.Has("users.signout") {
		t.Fatal("signed out on an outage")
	}
}

func TestValidateSSOAccessRefreshesExpiringTokens(t *testing.T) {
	e := setupSSO(t, "refresh-1")
	e.enableGroupSync()
	e.set(map[string]any{"lastValidatedAt": ago(10 * time.Minute), "expiresAt": types.NowDateTime().Add(time.Minute)})

	if err := e.validate(); err != nil {
		t.Fatal(err)
	}
	a := e.authentication()
	if a.GetString("accessToken") != "refreshed-refresh-1" || a.GetString("refreshToken") != "refresh-1" {
		t.Fatalf("tokens %q %q", a.GetString("accessToken"), a.GetString("refreshToken"))
	}
	if until := time.Until(a.GetDateTime("expiresAt").Time()); until < 50*time.Minute {
		t.Fatalf("expiresAt in %v", until)
	}
	if got := e.groupSyncs(); len(got) != 1 {
		t.Fatalf("scheduled %v", got)
	}
}

func TestValidateSSOAccessRevokesWhenRefreshIsRefused(t *testing.T) {
	e := setupSSO(t, "refresh-1")
	e.set(map[string]any{
		"lastValidatedAt": ago(10 * time.Minute), "expiresAt": types.NowDateTime().Add(time.Minute),
		"refreshToken": "revoked",
	})

	if err := e.validate(); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.b.info(); status != http.StatusUnauthorized {
		t.Fatalf("auth.info with a revoked session: %d", status)
	}
}

func TestValidateSSOAccessRefreshesWithBasicAuth(t *testing.T) {
	e := setupSSO(t, "refresh-1")
	e.idp.mu.Lock()
	e.idp.basicOnly = true
	e.idp.mu.Unlock()
	e.set(map[string]any{"lastValidatedAt": ago(10 * time.Minute), "expiresAt": types.NowDateTime().Add(time.Minute)})

	if err := e.validate(); err != nil {
		t.Fatal(err)
	}
	if got := e.authentication().GetString("accessToken"); got != "refreshed-refresh-1" {
		t.Fatalf("access token %q", got)
	}
	if e.queue.Events.Has("users.signout") {
		t.Fatal("signed out by a provider that takes the client's credentials in the header")
	}
}

func TestValidateSSOAccessReadsTokensCopiedFromNode(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	e := setupSSO(t, "refresh-1")
	encrypt := func(s string) string {
		t.Helper()
		v, err := vault.Encrypt(key, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	validate := func() {
		t.Helper()
		if err := auth.ValidateSSOAccess(context.Background(), e.app, auth.Config{SecretKey: key}, e.queue, e.user.Id); err != nil {
			t.Fatal(err)
		}
		if e.queue.Events.Has("users.signout") {
			t.Fatal("signed out with tokens import-postgres copied")
		}
	}

	// A new access token counts as validated, so the check is made due after.
	e.set(map[string]any{"accessToken": encrypt(e.authentication().GetString("accessToken"))})
	e.set(map[string]any{"lastValidatedAt": ago(10 * time.Minute)})
	validate()

	e.set(map[string]any{
		"refreshToken": encrypt("refresh-1"), "lastValidatedAt": ago(10 * time.Minute),
		"expiresAt": types.NowDateTime().Add(time.Minute),
	})
	validate()
	a := e.authentication()
	if a.GetString("accessToken") != "refreshed-refresh-1" || a.GetString("refreshToken") != "refresh-1" {
		t.Fatalf("tokens %q %q", a.GetString("accessToken"), a.GetString("refreshToken"))
	}
}

func TestValidateSSOAccessKeepsTokensOfAConcurrentSignIn(t *testing.T) {
	e := setupSSO(t, "")
	e.set(map[string]any{"lastValidatedAt": ago(10 * time.Minute)})

	// The person signs in again while the provider is asked. The handler
	// runs on the IdP's goroutine, so it sends its error back instead of
	// failing the test there.
	signIn := e.authentication()
	signedIn := make(chan error, 1)
	e.idp.mu.Lock()
	e.idp.onUserInfo = func() {
		e.idp.mu.Lock()
		e.idp.onUserInfo = nil
		e.idp.mu.Unlock()
		signIn.Set("accessToken", "from-sign-in")
		signedIn <- e.app.Save(signIn)
	}
	e.idp.mu.Unlock()

	if err := e.validate(); err != nil {
		t.Fatal(err)
	}
	if err := <-signedIn; err != nil {
		t.Fatal(err)
	}
	a := e.authentication()
	if got := a.GetString("accessToken"); got != "from-sign-in" {
		t.Fatalf("access token %q, want the sign-in's", got)
	}
	if time.Since(a.GetDateTime("lastValidatedAt").Time()) > time.Minute {
		t.Fatalf("lastValidatedAt not updated: %v", a.GetDateTime("lastValidatedAt"))
	}
}

func TestValidateSSOAccessWithoutAuthentications(t *testing.T) {
	e := setupSSO(t, "")
	if _, err := e.app.DB().Delete("user_authentications", nil).Execute(); err != nil {
		t.Fatal(err)
	}
	if err := e.validate(); err != nil {
		t.Fatal(err)
	}
	if e.queue.Events.Has("users.signout") {
		t.Fatal("signed out a user without authentications")
	}
}

func TestValidateSSOAccessJobKey(t *testing.T) {
	if got := (auth.ValidateSSOAccessProps{UserID: "abc"}).JobKey(); got != "validate-sso:abc" {
		t.Fatalf("job key %q", got)
	}
}

func TestAuthInfoChecksSSOAccess(t *testing.T) {
	e := setupSSO(t, "")
	account, err := e.app.FindRecordById(auth.AccountsCollection, e.user.GetString("accountId"))
	if err != nil {
		t.Fatal(err)
	}
	info := func(service string) int {
		t.Helper()
		token, err := auth.NewSessionToken(account, e.user.GetString("teamId"), service)
		if err != nil {
			t.Fatal(err)
		}
		if status, _ := e.call(token, "/api/auth.info", "{}"); status != http.StatusOK {
			t.Fatalf("auth.info: %d", status)
		}
		return len(e.queue.Jobs.Named(auth.ValidateSSOAccessTask))
	}

	// Her token is due for a check, but she just signed in.
	e.set(map[string]any{"lastValidatedAt": ago(10 * time.Minute)})
	if n := info("oidc"); n != 0 {
		t.Fatalf("%d validations after a fresh sign-in", n)
	}
	testutil.Set(t, e.app, e.user, "lastSignedInAt", ago(2*time.Hour))
	for _, c := range []struct {
		service string
		checked bool
	}{
		{"email", false},
		{"passkeys", true},
		{"oidc", true},
		{"", true},
	} {
		before := len(e.queue.Jobs.Named(auth.ValidateSSOAccessTask))
		if checked := info(c.service) > before; checked != c.checked {
			t.Errorf("%q session: checked %v, want %v", c.service, checked, c.checked)
		}
	}
	if got := e.queue.Jobs.Named(auth.ValidateSSOAccessTask)[0]; got != (auth.ValidateSSOAccessProps{UserID: e.user.Id}) {
		t.Fatalf("scheduled %v", got)
	}
}

func TestProvisionSchedulesGroupSync(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		e := setupSignIn(t)
		first := e.workspace(t)
		provider := onlyRecord(t, e.app, "authentication_providers", dbx.HashExp{"teamId": first.Team.Id})
		testutil.Set(t, e.app, provider, "settings", map[string]any{"groupSyncEnabled": enabled})

		p := googleProfile("ada", "ada@acme.com", "")
		p.AccessToken = "123"
		e.provision(t, first.Team.Id, p)

		got := e.queue.Jobs.Named(groupsync.Task)
		if !enabled {
			if len(got) != 0 {
				t.Errorf("scheduled %v with group sync off", got)
			}
			continue
		}
		a := onlyRecord(t, e.app, "user_authentications", dbx.HashExp{"userId": first.User.Id})
		if want := []any{groupsync.Props{UserAuthenticationID: a.Id}}; !reflect.DeepEqual(got, want) {
			t.Errorf("scheduled %v, want %v", got, want)
		}
	}
}
