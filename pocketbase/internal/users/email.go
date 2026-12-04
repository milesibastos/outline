package users

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

const (
	emailUpdateTokenType = "email-update"

	// emailUpdateTokenMaxAge is how long an email change link works
	// (getDetailsForEmailUpdateToken).
	emailUpdateTokenMaxAge = 10 * time.Minute
)

// email schedules one of Outline's emails, as BaseEmail.schedule: an
// EmailTask job with the template's name and props, in the transaction of
// app. Without SMTP settings nothing is scheduled.
func (h *handlers) email(app core.App, template string, props map[string]any) error {
	if !mail.Enabled(app) {
		app.Logger().Info("Email not sent: SMTP is not configured", "template", template)
		return nil
	}
	return h.deps.Jobs.Enqueue(app, "EmailTask", map[string]any{"templateName": template, "props": props})
}

// teamURL is Team.url.
func (h *handlers) teamURL(team *core.Record) string { return auth.TeamURL(h.deps.Auth, team) }

// newEmailUpdateToken is User.getEmailUpdateToken.
func newEmailUpdateToken(u *core.Record, email string) (string, error) {
	return security.NewJWT(map[string]any{
		"id":        u.Id,
		"createdAt": time.Now().UTC().Format(time.RFC3339Nano),
		"email":     email,
		"type":      emailUpdateTokenType,
	}, u.GetString("jwtSecret"), emailUpdateTokenMaxAge)
}

// readEmailUpdateToken is getDetailsForEmailUpdateToken: the user and the
// new email of a token that is less than ten minutes old.
func readEmailUpdateToken(app core.App, token string) (*core.Record, string, bool) {
	claims, err := security.ParseUnverifiedJWT(token)
	if err != nil || claims["type"] != emailUpdateTokenType {
		return nil, "", false
	}
	raw, _ := claims["createdAt"].(string)
	if createdAt, err := time.Parse(time.RFC3339Nano, raw); err != nil || time.Since(createdAt) > emailUpdateTokenMaxAge {
		return nil, "", false
	}
	id, _ := claims["id"].(string)
	u, err := findUser(app, id)
	if err != nil || u == nil {
		return nil, "", false
	}
	if _, err := security.ParseJWT(token, u.GetString("jwtSecret")); err != nil {
		return nil, "", false
	}
	email, _ := claims["email"].(string)
	return u, email, email != ""
}

// checkNewEmail rejects an email outside the team's allowed domains or
// already used in the team.
func checkNewEmail(app core.App, teamID, email string) error {
	domains, err := teamDomains(app, teamID)
	if err != nil {
		return err
	}
	if !isDomainAllowed(domains, email) {
		return api.ValidationError("The domain is not allowed for this workspace")
	}
	existing, err := app.FindRecordsByFilter(collectionName,
		"teamId = {:teamId} && deletedAt = '' && email:lower = {:email}", "", 1, 0,
		map[string]any{"teamId": teamID, "email": email})
	if err != nil {
		return err
	}
	if len(existing) > 0 {
		return api.ValidationError("User with email already exists")
	}
	return nil
}

// --- users.updateEmail (POST) ----------------------------------------------

func (h *handlers) requestEmailUpdate(r *service.Request, b api.Body) error {
	if auth.CurrentAuthType(r.E) != auth.AuthTypeApp {
		return &api.Error{Status: http.StatusForbidden, ID: "authorization_error", Message: "Invalid authentication type"}
	}
	app := r.E.App
	if !mail.Enabled(app) {
		return errEmailDisabled()
	}
	id, err := targetID(r, b)
	if err != nil {
		return err
	}
	email, err := b.Required("email")
	if err != nil {
		return err
	}
	if !validEmail(email) {
		return api.ValidationError("email: Invalid email address")
	}
	email = strings.ToLower(strings.TrimSpace(email))
	u, err := findUser(app, id)
	if err != nil {
		return err
	}
	if !policy.CanUser(r.Actor, "update", u) {
		return api.AuthorizationError()
	}
	if err := checkNewEmail(app, r.Actor.TeamID(), email); err != nil {
		return err
	}
	code, err := newEmailUpdateToken(u, email)
	if err != nil {
		return err
	}
	if err := h.email(app, "ConfirmUpdateEmail", map[string]any{
		"to":       email,
		"language": u.GetString("language"),
		"previous": u.GetString("email"),
		"code":     code,
		"teamUrl":  h.teamURL(r.Actor.Team),
	}); err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// --- users.updateEmail (GET) -----------------------------------------------

// confirmEmailUpdate follows the link of the confirmation email.
func (h *handlers) confirmEmailUpdate(r *service.Request, b api.Body) error {
	e := r.E
	if !mail.Enabled(e.App) {
		return errEmailDisabled()
	}
	code, err := b.Required("code")
	if err != nil {
		return err
	}
	// The emailed link has no follow parameter, so email clients and
	// anti-virus scanners that prefetch it change nothing.
	if follow, _ := b.String("follow"); follow == "" {
		return redirectOnClient(e, h.deps.Auth.URL+e.Request.URL.RequestURI()+"&follow=true")
	}
	err = e.App.RunInTransaction(func(tx core.App) error {
		u, email, ok := readEmailUpdateToken(tx, code)
		if !ok {
			return errExpiredToken
		}
		if !policy.CanUser(r.Actor, "update", u) {
			return api.AuthorizationError()
		}
		if err := checkNewEmail(tx, r.Actor.TeamID(), email); err != nil {
			return err
		}
		u.Set("email", email)
		return tx.WithContext(r.Audited(reqctx.EventOptions{})).Save(u)
	})
	if errors.Is(err, errExpiredToken) {
		return e.Redirect(http.StatusFound, "/?notice=expired-token")
	}
	if err != nil {
		return err
	}
	return e.Redirect(http.StatusFound, "/settings")
}

var errExpiredToken = api.InvalidRequestError("expired token")
