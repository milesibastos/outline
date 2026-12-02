package teams

import (
	"context"
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/pocketbase/dbx"
	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/pocketbase/ozzo-validation/v4/is"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// maxUserNameLength and maxEmailLength are UserValidation's.
const (
	maxUserNameLength = 255
	maxEmailLength    = 255
)

// teams.create ---------------------------------------------------------------

// create is teams.create: a new workspace for the signed-in person, with the
// sign-in providers of the current one, and a transfer URL that signs them
// in to it.
func (h *handlers) create(r *service.Request, b api.Body) error {
	name, err := b.Required("name")
	if err != nil {
		return err
	}
	var team, user *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if !r.Actor.CanTeam("createTeam", h.cfg.CloudHosted) {
			return api.AuthorizationError()
		}
		providers, err := tx.FindAllRecords("authentication_providers", dbx.HashExp{"teamId": r.Actor.TeamID()})
		if err != nil {
			return err
		}
		ctx := r.Audited(reqctx.EventOptions{})
		if team, err = h.createTeam(ctx, tx, name, providers); err != nil {
			return err
		}
		actor := r.Actor.User
		user, err = h.createAdmin(ctx, tx, team, actor.GetString("name"), actor.GetString("email"), actor.GetString("accountId"))
		return err
	})
	if err != nil {
		return err
	}
	token, err := auth.NewTransferToken(user, "")
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true, "data": map[string]any{
		"team":        auth.PresentTeam(r.E, h.cfg, team, nil),
		"transferUrl": auth.TeamBaseURL(r.E, h.cfg, team) + "/auth/redirect?token=" + token,
	}})
}

// createTeam is teamCreator: a workspace on a free subdomain derived from
// its name, connected to the given sign-in providers.
func (h *handlers) createTeam(ctx context.Context, tx core.App, name string, providers []*core.Record) (*core.Record, error) {
	subdomain, err := auth.AvailableSubdomain(tx, h.cfg, name)
	if err != nil {
		return nil, err
	}
	team, err := records.NewIn(tx, "teams")
	if err != nil {
		return nil, err
	}

	// The Team model's defaults, which differ from the columns' for these,
	// and its setPreferences hook.
	team.Load(map[string]any{
		"name":            name,
		"subdomain":       subdomain,
		"guestSignin":     true,
		"passkeysEnabled": true,
		"preferences":     map[string]any{"membersCanInvite": true},
		"lastActiveAt":    types.NowDateTime(),
	})
	if err := h.validateTeam(team); err != nil {
		return nil, err
	}
	if err := tx.SaveWithContext(ctx, team); err != nil {
		return nil, err
	}
	for _, p := range providers {
		copied, err := records.NewIn(tx, "authentication_providers")
		if err != nil {
			return nil, err
		}
		copied.Load(map[string]any{"teamId": team.Id, "name": p.GetString("name"), "providerId": p.GetString("providerId")})
		if err := tx.Save(copied); err != nil {
			return nil, err
		}
	}
	return team, nil
}

// createAdmin is User.createWithCtx for the first admin of a new
// workspace, linked to accountID when the person already has an account.
func (h *handlers) createAdmin(ctx context.Context, tx core.App, team *core.Record, name, email, accountID string) (*core.Record, error) {
	user, err := records.NewIn(tx, "users")
	if err != nil {
		return nil, err
	}
	language := h.cfg.DefaultLanguage
	if language == "" {
		language = "en_US"
	}
	user.Load(map[string]any{
		"teamId":    team.Id,
		"name":      name,
		"email":     email,
		"role":      "admin",
		"language":  language,
		"accountId": accountID,
		"jwtSecret": security.RandomStringWithAlphabet(128, "0123456789abcdef"),
	})
	if err := tx.Save(user); err != nil {
		return nil, err
	}

	// The save above carries no event options, so the users audit hook
	// (users.Register) skips it and the event is written here, whether or
	// not that hook is registered.
	return user, events.Record(ctx, tx, h.deps.Events, user, "create", nil)
}

// teams.requestDelete and teams.delete --------------------------------------

// requestDelete is teams.requestDelete: it emails the admin the code that
// confirms deleting the workspace.
func (h *handlers) requestDelete(r *service.Request, _ api.Body) error {
	if !mail.Enabled(r.E.App) {
		return api.ValidationError("Email support is not set up for this instance")
	}
	if !r.Actor.CanTeam("delete", h.cfg.CloudHosted) {
		return api.AuthorizationError()
	}
	user := r.Actor.User
	err := h.deps.Jobs.Enqueue(r.E.App, "EmailTask", map[string]any{
		"templateName": "ConfirmTeamDeleteEmail",
		"props": map[string]any{
			"to":                     user.GetString("email"),
			"language":               user.GetString("language"),
			"deleteConfirmationCode": deleteConfirmationCode(r.Actor.Team, user),
		},
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// delete is teams.delete: with email set up, the code from
// teams.requestDelete must match. The workspace is soft deleted, and
// CleanupDeletedTeamTask removes it later.
func (h *handlers) delete(r *service.Request, b api.Body) error {
	code, err := b.Required("code")
	if err != nil {
		return err
	}
	if !r.Actor.CanTeam("delete", h.cfg.CloudHosted) {
		return api.AuthorizationError()
	}
	team := r.Actor.Team
	if mail.Enabled(r.E.App) {
		want := deleteConfirmationCode(team, r.Actor.User)
		if subtle.ConstantTimeCompare([]byte(code), []byte(want)) != 1 {
			return api.ValidationError("The confirmation code was incorrect")
		}
	}
	team.Set("deletedAt", types.NowDateTime())
	if err := r.E.App.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "delete"}), team); err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// ambiguous are the characters Team.getDeleteConfirmationCode leaves out.
var ambiguous = regexp.MustCompile(`(?i)[l1io0]`)

// deleteConfirmationCode is Team.getDeleteConfirmationCode: eight
// characters of the md5 of the workspace id and the user's secret.
func deleteConfirmationCode(team, user *core.Record) string {
	sum := md5.Sum([]byte(team.Id + user.GetString("jwtSecret")))
	code := ambiguous.ReplaceAllString(hex.EncodeToString(sum[:]), "")
	return strings.ToUpper(code[:min(8, len(code))])
}

// installation.create ---------------------------------------------------------

// installationCreate is installation.create: the first workspace of a
// self-hosted deployment and its admin, who is then signed in.
func (h *handlers) installationCreate(e *core.RequestEvent) error {
	b, err := api.ReadBody(e)
	if err != nil {
		return err
	}
	teamName, err := requiredLength(b, "teamName", maxNameLength)
	if err != nil {
		return err
	}
	userName, err := requiredLength(b, "userName", maxUserNameLength)
	if err != nil {
		return err
	}
	userEmail, err := requiredLength(b, "userEmail", maxEmailLength)
	if err != nil {
		return err
	}
	if validation.Validate(userEmail, is.EmailFormat) != nil {
		return api.ValidationError("userEmail: Invalid email address")
	}

	ctx := reqctx.WithEvent(reqctx.WithActor(e.Request.Context(), reqctx.Actor{IP: e.RealIP()}), reqctx.EventOptions{})
	var team, account *core.Record
	err = e.App.RunInTransaction(func(tx core.App) error {
		n, err := tx.CountRecords("teams", dbx.HashExp{"deletedAt": ""})
		if err != nil {
			return err
		}
		if n > 0 {
			return api.ValidationError("Installation already has existing teams")
		}
		if team, err = h.createTeam(ctx, tx, teamName, nil); err != nil {
			return err
		}
		user, err := h.createAdmin(ctx, tx, team, userName, userEmail, "")
		if err != nil {
			return err
		}

		// The sign-in is recorded in the same transaction, as in Node, so a
		// failed sign-in leaves no workspace that refuses a second attempt.
		account, err = auth.RecordSignIn(tx, e, user, team, "email")
		return err
	})
	if err != nil {
		return err
	}
	return auth.StartSession(e, h.cfg, account, team, "email")
}

// requiredLength returns a string key of 1 to max characters.
func requiredLength(b api.Body, key string, max int) (string, error) {
	v, err := b.Required(key)
	if err != nil {
		return "", err
	}
	if n := utf8.RuneCountInString(v); n < 1 || n > max {
		return "", api.ValidationError("%s: must be between 1 and %d characters", key, max)
	}
	return v, nil
}
