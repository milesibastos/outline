package auth

import (
	"cmp"
	"database/sql"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/ozzo-validation/v4/is"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/routine"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/kv"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
)

// Email sign-in with a magic link or a code, a port of
// plugins/email/server/auth/email.ts:
//
//	POST /auth/email            send a sign-in link, or a six-digit code when
//	                            preferOTP is set, to a workspace user
//	GET  /auth/email.callback   open the link: a page that posts it back
//	POST /auth/email.callback   sign in with the link's token, or with the
//	                            code and email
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
		Email     string `json:"email" form:"email"`
		Client    string `json:"client" form:"client"`
		PreferOTP bool   `json:"preferOTP" form:"preferOTP"`
	}
	if err := e.BindBody(&body); err != nil {
		return api.ValidationError("Invalid request body")
	}
	email := strings.TrimSpace(body.Email)
	if email == "" || is.EmailFormat.Validate(email) != nil {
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

	base := h.teamBaseURL(e, team)

	// A user who signs in with a provider is sent to it instead.
	provider, err := e.App.FindFirstRecordByFilter("authentication_providers",
		"user_authentications_via_authenticationProviderId.userId ?= {:userId}", dbx.Params{"userId": user.Id})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if provider != nil {
		return e.JSON(http.StatusOK, map[string]any{"redirect": base + "/auth/" + provider.GetString("name")})
	}

	// The email carries either a link or a code to type on the login page.
	var content signinContent
	if body.PreferOTP {
		codes := kv.VerificationCodes(e.App)
		content.Code = codes.Generate()
		if err := codes.Store(team.Id, user.GetString("email"), content.Code); err != nil {
			return err
		}
	} else {
		token, err := newEmailSigninToken(user, e.RealIP())
		if err != nil {
			return err
		}
		content.Link = base + "/auth/email.callback?" + url.Values{
			"token":  {token},
			"client": {cmp.Or(body.Client, "web")},
		}.Encode()
	}
	message, err := signinEmail(user.GetString("email"), base, h.cfg.AppName, content)
	if err != nil {
		return err
	}

	// Sent in the background, as the Node server queues it, so a slow mail
	// server neither holds the request nor shows that the address exists.
	app := e.App
	routine.FireAndForget(func() {
		if err := mail.Send(app, message); err != nil {
			app.Logger().Error("Could not send the sign-in email", "userId", user.Id, "error", err)
		}
	})

	user.Set("lastSigninEmailSentAt", types.NowDateTime())
	if err := e.App.Save(user); err != nil {
		return err
	}
	return e.JSON(http.StatusOK, map[string]any{"success": true})
}

// emailCallback is /auth/email.callback. The link in the email opens a page
// that posts it back, so mail scanners that follow links do not spend it.
func (h *handlers) emailCallback(e *core.RequestEvent) error {
	if err := e.Request.ParseForm(); err != nil {
		return h.fail(e, errAuth("Invalid request"))
	}
	params := e.Request.Form

	// Only the page's own POST signs in: a GET, even with follow set, gets
	// the page, so another site cannot sign a browser in with a link to a
	// code. A signed-in browser's POST needs the CSRF token, as Node's
	// verifyCSRFToken requires on auth routes.
	if params.Get("follow") == "" || e.Request.Method != http.MethodPost {
		params.Set("follow", "true")
		name := api.CSRFCookieName
		if api.IsSecure(e) {
			name = api.CSRFSecureCookieName
		}
		if c, err := e.Request.Cookie(name); err == nil && c.Value != "" {
			params.Set(api.CSRFFieldName, c.Value)
		}
		return postOnClient(e, e.Request.URL.Path, params)
	}
	if err := api.VerifyCSRFToken(e, h.cfg.SecretKey, SessionCookie); err != nil {
		return h.fail(e, errAuth("Invalid or missing CSRF token"))
	}

	// A code is checked outside the sign-in's transaction, so a wrong guess
	// still counts towards the code's limit when the sign-in fails.
	token := params.Get("token")
	var codeUser *core.Record
	if token == "" {
		code, email := params.Get("code"), strings.TrimSpace(params.Get("email"))
		if code == "" && email == "" {
			return h.fail(e, errAuth("Missing token"))
		}
		if code == "" || email == "" {
			return h.fail(e, errAuth("Both code and email must be provided together"))
		}
		var err error
		if codeUser, err = h.verifyEmailCode(e, email, code); err != nil {
			return h.fail(e, err)
		}
	}
	var account, team, user *core.Record
	err := e.App.RunInTransaction(func(tx core.App) error {
		var err error
		if codeUser != nil {
			// Read again in the transaction, so a change made since the code
			// was checked, such as a suspension, is seen and kept by the
			// sign-in's save.
			user, err = tx.FindRecordById("users", codeUser.Id)
			if err != nil || !user.GetDateTime("deletedAt").IsZero() {
				return errInvalidCode()
			}
		} else if user, err = verifyEmailSigninToken(tx, token, e.RealIP()); err != nil {
			return err
		}
		team, err = tx.FindRecordById("teams", user.GetString("teamId"))
		if err != nil || !team.GetDateTime("deletedAt").IsZero() {
			return errAuth("Unknown team")
		}
		if !emailSigninEnabled(tx, team) {
			return errAuth("Disabled signin method")
		}

		// The link proves the email, so the user is linked to an account
		// as a verified email from a provider would be.
		account, err = signInUser(tx, user, team, e.RealIP(), "email", true)
		return err
	})
	if err != nil {
		return h.fail(e, err)
	}
	if params.Get("client") == clientDesktop {
		return h.desktopRedirect(e, user, team, "email")
	}
	return h.startSession(e, account, team, "email")
}

// verifyEmailCode finds the user a sign-in code was sent to, in the
// request's workspace, and spends the code.
func (h *handlers) verifyEmailCode(e *core.RequestEvent, email, code string) (*core.Record, error) {
	team, err := teamForHost(e.App, h.cfg, requestHost(e))
	if err != nil {
		return nil, err
	}
	if team == nil {
		return nil, errAuth("Unknown team")
	}
	user, err := findUserByEmail(e.App, team.Id, email)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, errInvalidCode()
	}
	codes := kv.VerificationCodes(e.App)
	ok, err := codes.Verify(team.Id, email, code)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errInvalidCode()
	}

	// Of two requests with the same code, only the one that spends it
	// signs in.
	if spent, err := codes.Spend(team.Id, email); err != nil || !spent {
		return nil, cmp.Or(err, error(errInvalidCode()))
	}
	return user, nil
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
// server/utils/jwt.ts. The Node server marks a token used in Redis; here a
// token is spent by any sign-in after it was issued, including the one it
// starts. Run it in a transaction with the sign-in's write, so two requests
// cannot both spend it.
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

	// ParseJWT also checks that the token has not expired.
	claims, err := security.ParseJWT(token, user.GetString("jwtSecret"))
	if err != nil {
		return nil, errAuth("Invalid or expired token")
	}
	if claims["ip"] != ip {
		return nil, errAuth("Token mismatch")
	}
	raw, _ := claims["createdAt"].(string)
	createdAt, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil, errAuth("Invalid token")
	}

	// Dates are stored to the millisecond.
	if !user.GetDateTime("lastSignedInAt").Time().Before(createdAt.Truncate(time.Millisecond)) {
		return nil, errAuth("Token has already been used")
	}
	return user, nil
}

var signinEmailHTML = template.Must(template.New("signin").Parse(
	`{{if .Code}}<p>Enter this verification code to sign in to {{.AppName}}:</p>` +
		`<p style="font-size:24px;font-weight:bold;letter-spacing:4px">{{.Code}}</p>` +
		`{{else}}<p>Click the link below to sign in to {{.AppName}}.</p>` +
		`<p><a href="{{.Link}}">Sign In</a></p>{{end}}` +
		`<p>If the {{.Kind}} expired, you can request a new one from your workspace’s sign-in page at: <a href="{{.TeamURL}}">{{.TeamURL}}</a></p>`))

// signinContent is what a sign-in email carries: a link, or a code to
// type on the login page.
type signinContent struct {
	Link, Code string
}

// signinEmail is a minimal SigninEmail template.
func signinEmail(to, teamURL, appName string, c signinContent) (mail.Message, error) {
	subject, kind, text := "Magic Sign-in Link", "link", "Use the link below to sign in to "+appName+":\n\n"+c.Link
	if c.Code != "" {
		subject, kind, text = "Sign-in verification code", "code", "Enter this verification code: "+c.Code
	}
	var html strings.Builder
	data := map[string]string{"AppName": appName, "Link": c.Link, "Code": c.Code, "Kind": kind, "TeamURL": teamURL}
	if err := signinEmailHTML.Execute(&html, data); err != nil {
		return mail.Message{}, err
	}
	return mail.Message{
		To:      to,
		Subject: subject,
		HTML:    html.String(),
		Text: text + "\n\nIf the " + kind + " expired, you can request a new one from your workspace’s sign-in page at: " +
			teamURL + "\n",
	}, nil
}

// botAgent matches the user agents of link scanners and crawlers, which are
// shown a button instead of a page that submits itself (isbot in Node).
var botAgent = regexp.MustCompile(`(?i)bot|crawl|spider|slurp|scan|preview|fetch|curl|wget|python|java/|go-http`)

var postOnClientHTML = template.Must(template.New("post").Parse(
	`<html lang="en"><head><title>Redirecting…</title></head><body>` +
		`<form id="redirect-form" method="POST" action="{{.Action}}">` +
		`{{range $key, $values := .Params}}{{range $values}}<input type="hidden" name="{{$key}}" value="{{.}}" />{{end}}{{end}}` +
		`{{if .Bot}}<p>If you are not redirected automatically, please click the button below.</p><input type="submit" value="Continue" />{{end}}` +
		`</form>` +
		`{{if not .Bot}}<script>document.getElementById('redirect-form').submit();</script>{{end}}` +
		`</body></html>`))

// postOnClient is redirectOnClient(url, "POST") in the Node server: a page
// whose form posts params to action.
func postOnClient(e *core.RequestEvent, action string, params url.Values) error {
	var page strings.Builder
	if err := postOnClientHTML.Execute(&page, map[string]any{
		"Action": action,
		"Params": params,
		"Bot":    botAgent.MatchString(e.Request.UserAgent()),
	}); err != nil {
		return err
	}
	return e.HTML(http.StatusOK, page.String())
}
