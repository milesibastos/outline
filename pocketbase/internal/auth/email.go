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

	token, err := newEmailSigninToken(user, e.RealIP())
	if err != nil {
		return err
	}
	link := base + "/auth/email.callback?" + url.Values{
		"token":  {token},
		"client": {cmp.Or(body.Client, "web")},
	}.Encode()
	message, err := signinEmail(user.GetString("email"), link, base, h.cfg.AppName)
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
	if params.Get("follow") == "" {
		params.Set("follow", "true")
		return postOnClient(e, e.Request.URL.Path, params)
	}

	token := params.Get("token")
	if token == "" {
		return h.fail(e, errAuth("Missing token"))
	}
	var account, team *core.Record
	err := e.App.RunInTransaction(func(tx core.App) error {
		user, err := verifyEmailSigninToken(tx, token, e.RealIP())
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

		user.Load(signedInFields(e.RealIP()))
		if err := tx.Save(user); err != nil {
			return err
		}

		// The link proves the email, so the user is linked to an account
		// as a verified email from a provider would be.
		account, err = linkAccount(tx, user, Profile{
			Provider:      "email",
			Email:         user.GetString("email"),
			EmailVerified: true,
			Name:          user.GetString("name"),
			AvatarURL:     user.GetString("avatarUrl"),
		})
		return err
	})
	if err != nil {
		return h.fail(e, err)
	}
	return h.startSession(e, account, team, "email")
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
	`<p>Click the link below to sign in to {{.AppName}}.</p>` +
		`<p><a href="{{.Link}}">Sign In</a></p>` +
		`<p>If the link expired, you can request a new one from your workspace’s sign-in page at: <a href="{{.TeamURL}}">{{.TeamURL}}</a></p>`))

// signinEmail is a minimal SigninEmail template.
func signinEmail(to, link, teamURL, appName string) (mail.Message, error) {
	var html strings.Builder
	data := map[string]string{"AppName": appName, "Link": link, "TeamURL": teamURL}
	if err := signinEmailHTML.Execute(&html, data); err != nil {
		return mail.Message{}, err
	}
	return mail.Message{
		To:      to,
		Subject: "Magic Sign-in Link",
		HTML:    html.String(),
		Text: "Use the link below to sign in to " + appName + ":\n\n" + link + "\n\n" +
			"If the link expired, you can request a new one from your workspace’s sign-in page at: " + teamURL + "\n",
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
