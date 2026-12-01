package auth

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
)

// Email sign-in with a magic link, a port of plugins/email/server/auth/email.ts:
//
//	POST /auth/email            send a sign-in link to a workspace user
//	GET  /auth/email.callback   open the link: a page that posts it back
//	POST /auth/email.callback   sign in with the link's token
//
// It is offered when SMTP is configured and the workspace allows guest
// sign-in (Team.emailSigninEnabled).

const (
	emailTokenType   = "email-signin"
	emailTokenMaxAge = 10 * time.Minute
)

// emailSigninEnabled is Team.emailSigninEnabled.
func emailSigninEnabled(app core.App, team *core.Record) bool {
	return team != nil && team.GetBool("guestSignin") && mail.Enabled(app)
}

// emailStart is POST /auth/email. It answers the same whether or not the
// email belongs to a user, so it does not tell who has an account.
func (h *handlers) emailStart(e *core.RequestEvent) error {
	var body struct {
		Email  string `json:"email" form:"email"`
		Client string `json:"client" form:"client"`
	}
	if err := e.BindBody(&body); err != nil {
		return api.ValidationError("Invalid request body")
	}
	email := strings.TrimSpace(body.Email)
	if at := strings.LastIndex(email, "@"); at <= 0 || at == len(email)-1 {
		return api.ValidationError("email: must be a valid email address")
	}

	team, err := teamForHost(e.App, h.cfg, requestHost(e))
	if err != nil {
		return err
	}
	if !emailSigninEnabled(e.App, team) {
		return api.AuthorizationError()
	}
	user, err := findUserByEmail(e.App, team.Id, email)
	if err != nil {
		return err
	}
	if user == nil {
		return e.JSON(http.StatusOK, map[string]any{"success": true})
	}

	// A user who signs in with a provider is sent to it instead.
	authn, err := e.App.FindFirstRecordByFilter("user_authentications", "userId = {:userId}", dbx.Params{"userId": user.Id})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if authn != nil {
		provider, err := e.App.FindRecordById("authentication_providers", authn.GetString("authenticationProviderId"))
		if err != nil {
			return err
		}
		return e.JSON(http.StatusOK, map[string]any{
			"redirect": h.teamBaseURL(e, team) + "/auth/" + provider.GetString("name"),
		})
	}

	token, err := newEmailSigninToken(user, e.RealIP())
	if err != nil {
		return err
	}
	link := h.teamBaseURL(e, team) + "/auth/email.callback?" + url.Values{
		"token":  {token},
		"client": {cmp.Or(body.Client, "web")},
	}.Encode()
	if err := mail.Send(e.App, signinEmail(user.GetString("email"), link, h.teamBaseURL(e, team), h.cfg.AppName)); err != nil {
		// As in the Node server, where sending is queued, the request still
		// succeeds.
		e.App.Logger().Error("Could not send the sign-in email", "userId", user.Id, "error", err)
	}

	user.Set("lastSigninEmailSentAt", types.NowDateTime())
	if err := e.App.Save(user); err != nil {
		return err
	}
	return e.JSON(http.StatusOK, map[string]any{"success": true})
}

// emailCallback is /auth/email.callback. The link in the email opens a page
// that posts it back, so mail scanners that follow links do not spend it.
func (h *handlers) emailCallback(e *core.RequestEvent) error {
	params := e.Request.URL.Query()
	if e.Request.Method == http.MethodPost {
		if err := e.Request.ParseForm(); err != nil {
			return h.failEmail(e, "Invalid request")
		}
		params = e.Request.Form
	}
	if params.Get("follow") == "" {
		params.Set("follow", "true")
		return postOnClient(e, e.Request.URL.Path, params)
	}

	token := params.Get("token")
	if token == "" {
		return h.failEmail(e, "Missing token")
	}
	var account, user, team *core.Record
	err := e.App.RunInTransaction(func(tx core.App) error {
		var err error
		user, err = verifyEmailSigninToken(tx, token, e.RealIP())
		if err != nil {
			return err
		}
		team, err = tx.FindRecordById("teams", user.GetString("teamId"))
		if err != nil || !team.GetDateTime("deletedAt").IsZero() {
			return errAuth("Unknown team")
		}
		if !emailSigninEnabled(tx, team) {
			return errAuth("Disabled signin method")
		}
		if !team.GetDateTime("suspendedAt").IsZero() {
			return errTeamSuspended()
		}
		if !user.GetDateTime("suspendedAt").IsZero() {
			return errUserSuspended()
		}

		now := types.NowDateTime()
		user.Load(map[string]any{
			"lastActiveAt":   now,
			"lastActiveIp":   e.RealIP(),
			"lastSignedInAt": now,
			"lastSignedInIp": e.RealIP(),
		})
		if err := tx.Save(user); err != nil {
			return err
		}
		account, err = userAccount(tx, user)
		return err
	})
	if err != nil {
		var authErr *Error
		if !errors.As(err, &authErr) {
			return err
		}
		if authErr.ID == "auth_error" {
			return h.failEmail(e, authErr.Message)
		}
		return h.fail(e, authErr)
	}
	return h.startSession(e, account, team, "email")
}

func (h *handlers) failEmail(e *core.RequestEvent, description string) error {
	return e.Redirect(http.StatusFound, "/?notice=auth-error&description="+url.QueryEscape(description))
}

// newEmailSigninToken is User.getEmailSigninToken: a token for the email
// link, signed with the user's secret and bound to the requester's IP.
func newEmailSigninToken(user *core.Record, ip string) (string, error) {
	return security.NewJWT(map[string]any{
		"id":        user.Id,
		"ip":        ip,
		"createdAt": time.Now().UTC().Format(time.RFC3339Nano),
		"type":      emailTokenType,
	}, user.GetString("jwtSecret"), emailTokenMaxAge)
}

// verifyEmailSigninToken is getUserForEmailSigninToken in
// server/utils/jwt.ts. A token is spent by the sign-in it starts: one issued
// before the user's last sign-in is refused. Run it in a transaction with
// the sign-in's write, so two requests cannot both spend it.
func verifyEmailSigninToken(tx core.App, token, ip string) (*core.Record, error) {
	unverified, err := security.ParseUnverifiedJWT(token)
	if err != nil || unverified["type"] != emailTokenType {
		return nil, errAuth("Invalid token")
	}
	id, _ := unverified["id"].(string)
	user, err := tx.FindRecordById("users", id)
	if err != nil || !user.GetDateTime("deletedAt").IsZero() {
		return nil, errAuth("Invalid token")
	}
	claims, err := security.ParseJWT(token, user.GetString("jwtSecret"))
	if err != nil {
		return nil, errAuth("Invalid or expired token")
	}
	if claims["ip"] != ip {
		return nil, errAuth("Token mismatch")
	}
	raw, _ := claims["createdAt"].(string)
	createdAt, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || time.Since(createdAt) > emailTokenMaxAge {
		return nil, errAuth("Expired token")
	}
	if !user.GetDateTime("lastSignedInAt").Time().Before(createdAt.Truncate(time.Millisecond)) {
		return nil, errAuth("Token has already been used")
	}
	return user, nil
}

// userAccount returns the account a workspace user signs in as when the
// sign-in has no provider identity, as with an email link: the user's
// account, else the account with the user's email, else a new one. The
// user's email is verified by the sign-in.
func userAccount(tx core.App, user *core.Record) (*core.Record, error) {
	accounts, err := tx.FindCachedCollectionByNameOrId(AccountsCollection)
	if err != nil {
		return nil, err
	}
	email := user.GetString("email")

	var account *core.Record
	if linked := user.GetString("accountId"); linked != "" {
		account, err = tx.FindRecordById(accounts, linked)
	} else {
		account, err = tx.FindAuthRecordByEmail(accounts, email)
		if errors.Is(err, sql.ErrNoRows) {
			account, err = nil, nil
		}
	}
	if err != nil {
		return nil, err
	}

	if account == nil {
		account = core.NewRecord(accounts)
		account.SetRandomPassword()
		account.Set("name", user.GetString("name"))
		account.Set("avatarUrl", user.GetString("avatarUrl"))
	}
	if account.Email() == "" {
		account.SetEmail(email)
	}
	if strings.EqualFold(account.Email(), email) {
		account.SetVerified(true)
	}
	if err := tx.Save(account); err != nil {
		return nil, err
	}
	if user.GetString("accountId") != account.Id {
		user.Set("accountId", account.Id)
		if err := tx.Save(user); err != nil {
			var errs validation.Errors
			if errors.As(err, &errs) && errs["accountId"] != nil {
				return nil, errAuth("This account already has a user in this workspace")
			}
			return nil, err
		}
	}
	return account, nil
}

// teamBaseURL is Team.url: the workspace's own URL when cloud hosted,
// otherwise the URL setting.
func (h *handlers) teamBaseURL(e *core.RequestEvent, team *core.Record) string {
	if u := teamURL(h.cfg, team); u != "" {
		return u
	}
	return h.baseURL(e)
}

// signinEmail is a minimal SigninEmail template.
func signinEmail(to, link, teamURL, appName string) mail.Message {
	return mail.Message{
		To:      to,
		Subject: "Magic Sign-in Link",
		Text: fmt.Sprintf("Use the link below to sign in to %s:\n\n%s\n\n"+
			"If the link expired, you can request a new one from your workspace’s sign-in page at: %s\n",
			appName, link, teamURL),
		HTML: fmt.Sprintf(`<p>Click the link below to sign in to %s.</p>`+
			`<p><a href="%s">Sign In</a></p>`+
			`<p>If the link expired, you can request a new one from your workspace’s sign-in page at: <a href="%s">%s</a></p>`,
			html.EscapeString(appName), html.EscapeString(link), html.EscapeString(teamURL), html.EscapeString(teamURL)),
	}
}

// botAgent matches the user agents of link scanners and crawlers, which are
// shown a button instead of a page that submits itself (isbot in Node).
var botAgent = regexp.MustCompile(`(?i)bot|crawl|spider|slurp|scan|preview|fetch|curl|wget|python|java/|go-http`)

// postOnClient is redirectOnClient(url, "POST") in the Node server: a page
// whose form posts params to action.
func postOnClient(e *core.RequestEvent, action string, params url.Values) error {
	var fields strings.Builder
	for key, values := range params {
		for _, v := range values {
			fmt.Fprintf(&fields, `<input type="hidden" name="%s" value="%s" />`, html.EscapeString(key), html.EscapeString(v))
		}
	}
	script := `<script>document.getElementById('redirect-form').submit();</script>`
	if botAgent.MatchString(e.Request.UserAgent()) {
		fields.WriteString(`<p>If you are not redirected automatically, please click the button below.</p><input type="submit" value="Continue" />`)
		script = ""
	}
	return e.HTML(http.StatusOK, `<html lang="en"><head><title>Redirecting…</title></head><body>`+
		`<form id="redirect-form" method="POST" action="`+html.EscapeString(action)+`">`+fields.String()+`</form>`+
		script+`</body></html>`)
}
