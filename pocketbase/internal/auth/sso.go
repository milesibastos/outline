package auth

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"golang.org/x/oauth2"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/groupsync"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/userauth"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file ports ValidateSSOAccessTask
// (server/queues/tasks/ValidateSSOAccessTask.ts) and the token checks it
// relies on: UserAuthentication.validateAccess and the OAuthClient of the
// sign-in plugins (server/utils/oauth.ts).

// ValidateSSOAccessTask is the name of the task that re-checks a user's
// access with the providers they signed in with.
const ValidateSSOAccessTask = "ValidateSSOAccessTask"

// ValidateSSOAccessProps are ValidateSSOAccessTask's.
type ValidateSSOAccessProps struct {
	UserID string `json:"userId"`
}

// JobKey runs one validation per user at a time: the Node task's job id,
// which also stands in for its mutex, since a keyed job is not queued again
// while it waits or runs.
func (p ValidateSSOAccessProps) JobKey() string { return "validate-sso:" + p.UserID }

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

// NewJWTSecret returns a new value for a user's jwtSecret, which signs
// their email sign-in and transfer tokens.
func NewJWTSecret() string { return security.RandomStringWithAlphabet(128, "0123456789abcdef") }

// touchValidated is UserAuthentication's setValidated and updateValidated
// hooks: a new access token counts as a validation of the person's access.
func touchValidated(e *core.RecordEvent) error {
	r := e.Record
	if (r.IsNew() && r.GetDateTime("lastValidatedAt").IsZero()) ||
		(!r.IsNew() && r.GetString("accessToken") != r.Original().GetString("accessToken")) {
		r.Set("lastValidatedAt", types.NowDateTime())
	}
	return e.Next()
}

// scheduleSSOValidation queues ValidateSSOAccessTask for the user, unless
// none of their authentications is due for a check, in which case the task
// would do nothing. A failure is logged: the request it comes from goes on.
func (h *handlers) scheduleSSOValidation(app core.App, userID string) {
	if h.queue == nil {
		return
	}
	due, err := app.CountRecords("user_authentications", dbx.HashExp{"userId": userID},
		dbx.NewExp("[[lastValidatedAt]] < {:cutoff}", dbx.Params{"cutoff": types.NowDateTime().Add(-validationInterval).String()}))
	if err == nil && due > 0 {
		err = h.queue.EnqueueWith(app, ValidateSSOAccessTask, ValidateSSOAccessProps{UserID: userID}, jobs.Options{})
	}
	if err != nil {
		app.Logger().Warn("Failed to schedule SSO validation", "userId", userID, "error", err)
	}
}

// ValidateSSOAccess is ValidateSSOAccessTask.perform. While any of the
// user's authentications is still valid, it queues SyncUserGroupsTask for
// each one the provider was just asked about. When the providers refuse
// them all, the user's sessions are revoked and users.signout is recorded,
// which closes their realtime and collaboration connections. Any other
// error is returned, so the task is retried.
//
// Sessions here are the PocketBase account's tokens, so revoking them signs
// the person out of every workspace, where the Node server only rotates the
// workspace user's jwtSecret (which is rotated here too).
func ValidateSSOAccess(ctx context.Context, app core.App, cfg Config, q Queue, userID string) error {
	authentications, err := app.FindAllRecords("user_authentications", dbx.HashExp{"userId": userID})
	if err != nil || len(authentications) == 0 {
		return err
	}

	var lastErr error
	var valid bool
	for _, a := range authentications {
		provider, err := app.FindRecordById("authentication_providers", a.GetString("authenticationProviderId"))
		if err != nil {
			return fmt.Errorf("authentication provider of user authentication %s: %w", a.Id, err)
		}
		ok, asked, err := validateAccess(ctx, app, cfg, a, provider)
		if err != nil {
			lastErr = err
			continue
		}
		valid = valid || ok

		// Re-sync group memberships from each provider that was just asked.
		if ok && asked {
			if err := groupsync.Schedule(app, q, provider, a.Id); err != nil {
				return err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if valid {
		return nil
	}
	if lastErr != nil {
		return lastErr
	}

	// The user is read in the transaction, so saving it cannot undo a change
	// made since.
	return app.RunInTransaction(func(tx core.App) error {
		user, err := records.FindByPk(tx, "users", userID, false)
		if user == nil || err != nil {
			return err
		}
		tx.Logger().Info("Authentication token no longer valid", "userId", user.Id)
		return revokeSessions(tx, q, user)
	})
}

// revokeSessions signs the user out after their access was revoked at the
// provider: User.rotateJwtSecret, the account's token key (which every
// session is signed with) and the users.signout event with the reason.
func revokeSessions(tx core.App, pub events.Publisher, user *core.Record) error {
	user.Set("jwtSecret", NewJWTSecret())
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
// the authentication's tokens are still accepted by its provider (an
// authentication_providers record), refreshing an expiring access token
// first, and whether the provider was asked: an authentication validated in
// the last five minutes is trusted as it is. A provider without a client to
// check tokens with (Slack) only has the check recorded.
func validateAccess(ctx context.Context, app core.App, cfg Config, a, provider *core.Record) (valid, asked bool, err error) {
	if time.Since(a.GetDateTime("lastValidatedAt").Time()) < validationInterval {
		app.Logger().Debug("Recently validated, skipping access token validation", "id", a.Id)
		return true, false, nil
	}

	if client := oauthClientFor(app, cfg, provider); client != nil {
		var accessToken string
		accessToken, err = refreshAccessTokenIfNeeded(ctx, app, cfg, client, a)
		if err == nil {
			err = client.userInfo(ctx, accessToken)
		}
	}
	if errors.Is(err, errAccessRevoked) {
		return false, true, nil
	}
	if err != nil {
		return false, true, err
	}

	// Only lastValidatedAt is written: saving a would put back the tokens it
	// was read with over any a sign-in stored while the provider was asked.
	now := types.NowDateTime()
	if _, err := app.NonconcurrentDB().Update("user_authentications",
		dbx.Params{"lastValidatedAt": now.String()}, dbx.HashExp{"id": a.Id}).Execute(); err != nil {
		return true, true, err
	}
	a.Set("lastValidatedAt", now)
	return true, true, nil
}

// refreshAccessTokenIfNeeded is UserAuthentication.refreshAccessTokenIfNeeded:
// an access token that expires within five minutes is exchanged with the
// refresh token, when there is one. The new tokens are saved right away, as
// the provider may have rotated the refresh token. It returns the access
// token to use. The stored access token is only read when it is not
// replaced, so a refresh can stand in for one that does not decrypt.
func refreshAccessTokenIfNeeded(ctx context.Context, app core.App, cfg Config, client *oauthClient, a *core.Record) (string, error) {
	// Some providers send no expiry, in which case the token cannot be
	// refreshed and is assumed valid until signed out.
	expiresAt := a.GetDateTime("expiresAt")
	if expiresAt.IsZero() || expiresAt.Time().After(time.Now().Add(validationInterval)) {
		return userauth.AccessToken(a, cfg.SecretKey)
	}
	refreshToken, err := userauth.RefreshToken(a, cfg.SecretKey)
	if err != nil {
		return "", err
	}
	if refreshToken == "" {
		return userauth.AccessToken(a, cfg.SecretKey)
	}
	app.Logger().Info("Refreshing expiring access token", "id", a.Id, "userId", a.GetString("userId"))
	token, err := client.rotateToken(ctx, refreshToken)
	if err != nil {
		return "", err
	}

	// The tokens are saved on the record as it is now: saving a would put
	// back the fields it was read with (the provider, the scopes) over a
	// sign-in made while the provider was asked.
	err = app.RunInTransaction(func(tx core.App) error {
		current, err := tx.FindRecordById("user_authentications", a.Id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		userauth.SetTokens(current, cfg.SecretKey, token.AccessToken, token.RefreshToken)
		current.Set("expiresAt", token.Expiry)
		return tx.Save(current)
	})
	if err != nil {
		return "", err
	}
	app.Logger().Info("Successfully refreshed expired access token", "id", a.Id, "userId", a.GetString("userId"))
	return token.AccessToken, nil
}

// oauthClient is the OAuthClient of a sign-in plugin: the endpoints and
// credentials that check and refresh a person's tokens.
type oauthClient struct {
	config      oauth2.Config
	userInfoURL string
}

// oauthClientFor returns the client of a configured provider whose plugin
// has one (AuthenticationProvider.oauthClient), else nil. record is the
// workspace's authentication_providers record.
func oauthClientFor(app core.App, cfg Config, record *core.Record) *oauthClient {
	name := record.GetString("name")
	spec := providers[name]
	if !spec.oauthClient {
		return nil
	}
	provider, err := providerFor(app, name)
	if err != nil {
		return nil
	}
	tokenURL := provider.TokenURL()
	if spec.refreshURL != nil {
		tokenURL = cmp.Or(spec.refreshURL(cfg, record), tokenURL)
	}

	// The client's credentials go to the token endpoint the way sign-in sends
	// them (PocketBase's client detects it), so a provider that only accepts
	// them in the Authorization header can refresh too.
	return &oauthClient{
		config: oauth2.Config{
			ClientID:     provider.ClientId(),
			ClientSecret: provider.ClientSecret(),
			Endpoint:     oauth2.Endpoint{TokenURL: tokenURL},
		},
		userInfoURL: provider.UserInfoURL(),
	}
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

// rotateToken is OAuthClient.rotateToken: it exchanges the refresh token for
// a new access token. The refresh token is kept when the provider returns
// none. As in Node, an error status with a JSON body is errAccessRevoked,
// whatever its OAuth error (invalid_client included), while one whose body
// is not JSON is an error to retry, as Node's response.json() fails first.
// An outage (providerStatus) is an error to retry too.
func (c *oauthClient) rotateToken(ctx context.Context, refreshToken string) (*oauth2.Token, error) {
	ctx = context.WithValue(ctx, oauth2.HTTPClient, ssoHTTPClient)
	token, err := c.config.TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken}).Token()
	var retrieveErr *oauth2.RetrieveError
	if !errors.As(err, &retrieveErr) || retrieveErr.Response == nil {
		return token, err
	}
	statusErr := providerStatus(retrieveErr.Response)
	switch {
	case statusErr == nil && retrieveErr.ErrorCode == "":
		return nil, err
	case statusErr == nil:
		// Some servers answer a refused refresh with a success status and
		// an OAuth error in the body.
		return nil, errAccessRevoked
	case !errors.Is(statusErr, errAccessRevoked):
		return nil, statusErr
	case !json.Valid(retrieveErr.Body):
		return nil, fmt.Errorf("%s answered %d without JSON: %w",
			c.config.Endpoint.TokenURL, retrieveErr.Response.StatusCode, err)
	}
	return nil, errAccessRevoked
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
