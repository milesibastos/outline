package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/kv"
)

// Desktop sign-in, as signIn and GET /auth/redirect in the Node server: a
// sign-in started from the desktop app ends on the web app's
// /desktop-redirect page with a short-lived transfer token, which hands it
// back to the app, and the app exchanges the token for its own session at
// GET /auth/redirect.

const (
	clientDesktop        = "desktop"
	transferTokenType    = "transfer"
	transferTokenMaxAge  = time.Minute
	transferClaimMaxAge  = 2 * time.Minute
	transferClaimKeyBase = "transfer_token:"
)

// desktopRedirect sends a sign-in made for the desktop app back to it.
func (h *handlers) desktopRedirect(e *core.RequestEvent, user, team *core.Record, service string) error {
	token, err := newTransferToken(user, service)
	if err != nil {
		return err
	}
	return e.Redirect(http.StatusFound, teamURL(h.cfg, team)+"/desktop-redirect?token="+url.QueryEscape(token))
}

// transferRedirect is GET /auth/redirect: it exchanges a transfer token for
// a session, once.
func (h *handlers) transferRedirect(e *core.RequestEvent) error {
	token := e.Request.URL.Query().Get("token")
	if token == "" {
		return h.fail(e, errAuth("Missing token"))
	}
	user, service, err := verifyTransferToken(e.App, token)
	if err != nil {
		return h.fail(e, err)
	}
	team, err := e.App.FindRecordById("teams", user.GetString("teamId"))
	if err != nil || !team.GetDateTime("deletedAt").IsZero() {
		return h.fail(e, errAuth("Unknown team"))
	}
	if !team.GetDateTime("suspendedAt").IsZero() {
		return h.fail(e, errTeamSuspended())
	}
	if !user.GetDateTime("suspendedAt").IsZero() {
		return h.fail(e, errUserSuspended())
	}
	account, err := e.App.FindRecordById(AccountsCollection, user.GetString("accountId"))
	if err != nil {
		return h.fail(e, errAuth("Invalid token"))
	}

	// As updateActiveAt in Node, so the token cannot be used again.
	if _, err := e.App.DB().Update("users",
		dbx.Params{"lastActiveAt": types.NowDateTime().String()}, dbx.HashExp{"id": user.Id},
	).Execute(); err != nil {
		return err
	}
	return h.startSession(e, account, user, team, service)
}

// newTransferToken is User.getTransferToken: a one-minute token signed with
// the user's secret.
func newTransferToken(user *core.Record, service string) (string, error) {
	return security.NewJWT(map[string]any{
		"id":        user.Id,
		"createdAt": time.Now().UTC().Format(time.RFC3339Nano),
		"type":      transferTokenType,
		"service":   service,
	}, user.GetString("jwtSecret"), transferTokenMaxAge)
}

// verifyTransferToken is getUserForJWT(token, ["transfer"]): the token must
// be signed by the user, unexpired, older than the user's last activity and
// not claimed before.
func verifyTransferToken(app core.App, token string) (*core.Record, string, error) {
	unverified, err := security.ParseUnverifiedJWT(token)
	if err != nil || unverified["type"] != transferTokenType {
		return nil, "", errAuth("Invalid token")
	}
	id, _ := unverified["id"].(string)
	user, err := app.FindRecordById("users", id)
	if err != nil || !user.GetDateTime("deletedAt").IsZero() {
		return nil, "", errAuth("Invalid token")
	}
	claims, err := security.ParseJWT(token, user.GetString("jwtSecret"))
	if err != nil {
		return nil, "", errAuth("Invalid or expired token")
	}
	raw, _ := claims["createdAt"].(string)
	createdAt, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil, "", errAuth("Invalid token")
	}
	if last := user.GetDateTime("lastActiveAt"); !last.IsZero() && last.Time().After(createdAt) {
		return nil, "", errAuth("Token has already been used")
	}

	// Claimed atomically, so two requests cannot both redeem it.
	sum := sha256.Sum256([]byte(token))
	n, err := kv.New(app).Incr(transferClaimKeyBase+hex.EncodeToString(sum[:]), transferClaimMaxAge)
	if err != nil {
		return nil, "", err
	}
	if n != 1 {
		return nil, "", errAuth("Token has already been used")
	}
	service, _ := claims["service"].(string)
	return user, service, nil
}
