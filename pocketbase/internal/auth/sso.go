package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/groupsync"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file ports ValidateSSOAccessTask
// (server/queues/tasks/ValidateSSOAccessTask.ts) and the token checks it
// relies on: UserAuthentication.validateAccess and the OAuthClient of the
// sign-in plugins (server/utils/oauth.ts).

// ValidateSSOAccessTask is the name of the task that re-checks a user's
// access with the providers they signed in with.
const ValidateSSOAccessTask = "ValidateSSOAccessTask"

// validateSSOProps are ValidateSSOAccessTask's.
type validateSSOProps struct {
	UserID string `json:"userId"`
}

// JobKey runs one validation per user at a time: the Node task's job id,
// which also stands in for its mutex, since a keyed job is not queued again
// while it waits or runs.
func (p validateSSOProps) JobKey() string { return "validate-sso:" + p.UserID }

// validationInterval is how long a validated authentication is trusted
// before the provider is asked again.
const validationInterval = 5 * time.Minute

// ssoRevalidateAfter is how long after signing in a session is checked
// against the providers again (auth.info).
const ssoRevalidateAfter = time.Hour

// nonSSOServices are the sign-in methods whose sessions are not checked
// against the providers (NON_SSO_SERVICES of auth.info). Passkeys are, so
// removal at a provider the user also has applies.
var nonSSOServices = []string{"email"}

// errAccessRevoked is the provider refusing the stored tokens
// (AuthenticationError, "authentication_required").
var errAccessRevoked = errors.New("the provider no longer accepts the stored tokens")

// ssoHTTPClient calls the providers' token and userinfo endpoints.
var ssoHTTPClient = &http.Client{Timeout: 30 * time.Second}

// RegisterTasks registers ValidateSSOAccessTask on q. cfg tells whether
// Outline is cloud hosted, which picks the Azure token endpoint.
func RegisterTasks(q *jobs.Queue, cfg Config) {
	jobs.Define(q, ValidateSSOAccessTask, jobs.TaskOptions{MaxAttempts: 2, Priority: jobs.PriorityBackground},
		func(ctx context.Context, app core.App, p validateSSOProps) error {
			return validateSSOAccess(ctx, app, cfg, q, p.UserID)
		})
}

// scheduleSSOValidation queues ValidateSSOAccessTask for the user. A failure
// is logged: the request it comes from goes on.
func (h *handlers) scheduleSSOValidation(app core.App, userID string) {
	if h.queue == nil {
		return
	}
	if err := h.queue.EnqueueWith(app, ValidateSSOAccessTask, validateSSOProps{UserID: userID}, jobs.Options{}); err != nil {
		app.Logger().Warn("Failed to schedule SSO validation", "userId", userID, "error", err)
	}
}

// validateSSOAccess is ValidateSSOAccessTask.perform. While any of the
// user's authentications is still valid, it queues SyncUserGroupsTask for
// each one the provider was just asked about. When the providers refuse
// them all, the user's sessions are revoked and users.signout is recorded,
// which closes their realtime and collaboration connections. Any other
// error is returned, so the task is retried.
//
// Sessions here are the PocketBase account's tokens, so revoking them signs
// the person out of every workspace, where the Node server only rotates the
// workspace user's jwtSecret (which is rotated here too).
func validateSSOAccess(ctx context.Context, app core.App, cfg Config, q Queue, userID string) error {
	authentications, err := app.FindAllRecords("user_authentications", dbx.HashExp{"userId": userID})
	if err != nil || len(authentications) == 0 {
		return err
	}

	var lastErr error
	var valid bool
	var fresh []*core.Record
	for _, a := range authentications {
		previous := a.GetDateTime("lastValidatedAt")
		ok, err := validateAccess(ctx, app, cfg, a)
		if err != nil {
			lastErr = err
			continue
		}
		valid = valid || ok
		if ok && a.GetDateTime("lastValidatedAt").After(previous) {
			fresh = append(fresh, a)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if valid {
		// Re-sync group memberships from each provider that was just asked.
		for _, a := range fresh {
			if err := q.EnqueueWith(app, groupsync.Task, groupsync.Props{UserAuthenticationID: a.Id}, jobs.Options{}); err != nil {
				return err
			}
		}
		return nil
	}
	if lastErr != nil {
		return lastErr
	}

	user, err := records.FindByPk(app, "users", userID, false)
	if user == nil || err != nil {
		return err
	}
	app.Logger().Info("Authentication token no longer valid", "userId", user.Id)
	return app.RunInTransaction(func(tx core.App) error {
		return revokeSessions(tx, q, user)
	})
}

// revokeSessions signs the user out after their access was revoked at the
// provider: User.rotateJwtSecret, the account's token key (which every
// session is signed with) and the users.signout event with the reason.
func revokeSessions(tx core.App, pub events.Publisher, user *core.Record) error {
	user.Set("jwtSecret", security.RandomStringWithAlphabet(128, "0123456789abcdef"))
	if err := tx.Save(user); err != nil {
		return err
	}
	if accountID := user.GetString("accountId"); accountID != "" {
		account, err := tx.FindRecordById(AccountsCollection, accountID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if account != nil {
			account.RefreshTokenKey()
			if err := tx.Save(account); err != nil {
				return err
			}
		}
	}
	actor := reqctx.Actor{UserID: user.Id, TeamID: user.GetString("teamId")}
	ctx := reqctx.WithEvent(reqctx.WithActor(context.Background(), actor), reqctx.EventOptions{
		Data: map[string]any{"name": user.GetString("name"), "reason": "sso_revoked"},
	})
	return events.Record(ctx, tx, pub, user, "signout", nil)
}

// validateAccess is UserAuthentication.validateAccess: it reports whether
// the authentication's tokens are still accepted by the provider,
// refreshing an expiring access token first. An authentication validated
// in the last five minutes is trusted without asking. A provider without a
// client to check tokens with (Slack) only has the check recorded.
func validateAccess(ctx context.Context, app core.App, cfg Config, a *core.Record) (bool, error) {
	if time.Since(a.GetDateTime("lastValidatedAt").Time()) < validationInterval {
		app.Logger().Debug("Recently validated, skipping access token validation", "id", a.Id)
		return true, nil
	}
	provider, err := app.FindRecordById("authentication_providers", a.GetString("authenticationProviderId"))
	if err != nil {
		return false, fmt.Errorf("authentication provider of user authentication %s: %w", a.Id, err)
	}

	client := oauthClientFor(app, cfg, provider.GetString("name"))
	err = refreshAccessTokenIfNeeded(ctx, app, client, a)
	if err == nil && client != nil {
		err = client.userInfo(ctx, a.GetString("accessToken"))
	}
	if errors.Is(err, errAccessRevoked) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	a.Set("lastValidatedAt", types.NowDateTime())
	return true, app.Save(a)
}

// refreshAccessTokenIfNeeded is UserAuthentication.refreshAccessTokenIfNeeded:
// an access token that expires within five minutes is exchanged with the
// refresh token, when there is one and the provider has a client.
func refreshAccessTokenIfNeeded(ctx context.Context, app core.App, client *oauthClient, a *core.Record) error {
	expiresAt := a.GetDateTime("expiresAt")

	// Some providers send no expiry, in which case the token cannot be
	// refreshed and is assumed valid until signed out.
	if expiresAt.IsZero() || expiresAt.Time().After(time.Now().Add(validationInterval)) || a.GetString("refreshToken") == "" {
		return nil
	}
	if client == nil {
		return nil
	}
	app.Logger().Info("Refreshing expiring access token", "id", a.Id, "userId", a.GetString("userId"))
	token, err := client.rotateToken(ctx, a.GetString("accessToken"), a.GetString("refreshToken"))
	if err != nil {
		return err
	}

	// Not all providers return a new refresh token.
	if token.RefreshToken != "" {
		a.Set("refreshToken", token.RefreshToken)
	}
	if token.AccessToken != a.GetString("accessToken") {
		a.Set("lastValidatedAt", types.NowDateTime())
	}
	a.Set("accessToken", token.AccessToken)
	a.Set("expiresAt", token.ExpiresAt)
	if err := app.Save(a); err != nil {
		return err
	}
	app.Logger().Info("Successfully refreshed expired access token", "id", a.Id, "userId", a.GetString("userId"))
	return nil
}

// oauthClient is the OAuthClient of a sign-in plugin: the endpoints and
// credentials that check and refresh a person's tokens.
type oauthClient struct {
	clientID, clientSecret string
	tokenURL, userInfoURL  string
	// tenantTokenURL, when set, gives the token endpoint for an access
	// token, as AzureClient.rotateToken uses the token's tenant.
	tenantTokenURL func(accessToken string) string
}

// oauthClientFor returns the client of a configured provider whose plugin
// has one (AuthenticationProvider.oauthClient), else nil.
func oauthClientFor(app core.App, cfg Config, name string) *oauthClient {
	if !providers[name].oauthClient {
		return nil
	}
	provider, err := providerFor(app, name)
	if err != nil {
		return nil
	}
	c := &oauthClient{
		clientID:     provider.ClientId(),
		clientSecret: provider.ClientSecret(),
		tokenURL:     provider.TokenURL(),
		userInfoURL:  provider.UserInfoURL(),
	}
	if name == "azure" && !cfg.CloudHosted {
		c.tenantTokenURL = azureTenantTokenURL
	}
	return c
}

// azureTenantTokenURL is the token endpoint of the tenant an Azure access
// token was issued by, or "" when it names none.
func azureTenantTokenURL(accessToken string) string {
	claims, err := security.ParseUnverifiedJWT(accessToken)
	if err != nil {
		return ""
	}
	tid, _ := claims["tid"].(string)
	if tid == "" {
		return ""
	}
	return "https://login.microsoftonline.com/" + url.PathEscape(tid) + "/oauth2/v2.0/token"
}

// userInfo is OAuthClient.userInfo: the provider's userinfo endpoint must
// accept the access token. A refusal is errAccessRevoked.
func (c *oauthClient) userInfo(ctx context.Context, accessToken string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.userInfoURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	res, err := ssoHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	if err := providerStatus(res); err != nil {
		return err
	}

	// The claims come as JSON, or as a JWT when the client registration asks
	// for signed responses (parseUserInfoResponse).
	mediaType, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if mediaType == "application/jwt" {
		if _, err := security.ParseUnverifiedJWT(strings.TrimSpace(string(body))); err != nil {
			return fmt.Errorf("failed to decode application/jwt userinfo response: %w", err)
		}
		return nil
	}
	if !json.Valid(body) {
		return fmt.Errorf("expected JSON response from %s, got: %.200s", c.userInfoURL, body)
	}
	return nil
}

// rotatedToken is what a refresh returned.
type rotatedToken struct {
	AccessToken  string
	RefreshToken string
	// ExpiresAt is empty when the provider gave no expiry.
	ExpiresAt types.DateTime
}

// rotateToken is OAuthClient.rotateToken: it exchanges the refresh token for
// a new access token. A refusal is errAccessRevoked.
func (c *oauthClient) rotateToken(ctx context.Context, accessToken, refreshToken string) (*rotatedToken, error) {
	endpoint := c.tokenURL
	if c.tenantTokenURL != nil {
		if u := c.tenantTokenURL(accessToken); u != "" {
			endpoint = u
		}
	}
	form := url.Values{
		"client_id":     {c.clientID},
		"client_secret": {c.clientSecret},
		"refresh_token": {refreshToken},
		"grant_type":    {"refresh_token"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := ssoHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	// As the Node client, the body is read as JSON before the status is
	// looked at, so an answer that is not JSON is an error to retry.
	var data struct {
		AccessToken  string  `json:"access_token"`
		RefreshToken string  `json:"refresh_token"`
		ExpiresIn    float64 `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&data); err != nil {
		return nil, fmt.Errorf("token refresh at %s: %w", endpoint, err)
	}
	if err := providerStatus(res); err != nil {
		return nil, err
	}
	token := &rotatedToken{AccessToken: data.AccessToken, RefreshToken: data.RefreshToken}
	if data.ExpiresIn > 0 {
		token.ExpiresAt = types.NowDateTime().Add(time.Duration(data.ExpiresIn * float64(time.Second)))
	}
	return token, nil
}

// providerStatus turns a provider's error status into an error. The Node
// client counts every error status as revoked access; here an outage (a
// server error or rate limit) is an error to retry instead, so it does not
// sign everyone out.
func providerStatus(res *http.Response) error {
	switch {
	case res.StatusCode >= 200 && res.StatusCode < 300:
		return nil
	case res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests:
		return fmt.Errorf("%s answered %d", res.Request.URL.Redacted(), res.StatusCode)
	default:
		return errAccessRevoked
	}
}
