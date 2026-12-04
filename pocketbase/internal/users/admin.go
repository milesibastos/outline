package users

import (
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// --- users.update_role -----------------------------------------------------

func (h *handlers) updateRole(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	role, ok, err := b.OneOf("role", roles...)
	if err != nil {
		return err
	}
	if !ok {
		return api.ValidationError("role: Required")
	}
	actor := r.Actor
	var u *core.Record
	var name string
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if u, err = findUser(tx, id); err != nil {
			return err
		}
		if !policy.CanUser(actor, "update", u) {
			return api.AuthorizationError()
		}
		current := u.GetString("role")
		if current == role {
			return api.ValidationError("User is already in that role")
		}
		if u.Id == actor.ID() {
			return api.ValidationError("You cannot change your own role")
		}
		if policy.IsRoleLower(role, current) {
			name = "demote"
		} else {
			name = "promote"
		}
		if !policy.CanUser(actor, name, u) {
			return api.AuthorizationError()
		}
		if role == policy.RoleGuest {
			if !policy.CanAddGuest(actor) {
				return api.AuthorizationError()
			}
			if err := checkGuestEmail(tx, u.GetString("teamId"), u.GetString("email")); err != nil {
				return err
			}
		}
		u.Set("role", role)
		if err := tx.WithContext(r.Audited(reqctx.EventOptions{Name: name})).Save(u); err != nil {
			return err
		}
		// Guests cannot be members of groups.
		if role == policy.RoleGuest {
			return h.removeFromGroups(r, tx, u)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if name == "demote" {
		h.deps.Disconnect(r, []string{u.Id})
	}
	return h.respond(r, u)
}

// removeFromGroups deletes the user's group memberships with a
// groups.remove_user event each, as GroupUser.destroyWithCtx does.
func (h *handlers) removeFromGroups(r *service.Request, tx core.App, u *core.Record) error {
	memberships, err := tx.FindAllRecords("group_users", dbx.HashExp{"userId": u.Id})
	if err != nil {
		return err
	}
	ctx := r.Audited(reqctx.EventOptions{})
	for _, gu := range memberships {
		// Audited here, as group_users may not be registered for events.
		if err := tx.WithContext(reqctx.WithoutEvent(r.Ctx)).Delete(gu); err != nil {
			return err
		}
		if err := events.Record(ctx, tx, h.deps.Events, gu, "remove_user", nil); err != nil {
			return err
		}
	}
	return nil
}

// teamDomains are the team's allowed email domains, in lowercase.
func teamDomains(app core.App, teamID string) ([]string, error) {
	recs, err := app.FindAllRecords("team_domains", dbx.HashExp{"teamId": teamID})
	if err != nil {
		return nil, err
	}
	out := make([]string, len(recs))
	for i, rec := range recs {
		out[i] = strings.ToLower(rec.GetString("name"))
	}
	return out, nil
}

// isTeamDomain is Team.isTeamDomain: the email's domain is one of domains.
func isTeamDomain(domains []string, email string) bool {
	return slices.Contains(domains, strings.ToLower(email[strings.LastIndex(email, "@")+1:]))
}

// isDomainAllowed is Team.isDomainAllowed: true when the team has no
// allowed domains, or the email's domain is one of them.
func isDomainAllowed(domains []string, email string) bool {
	return len(domains) == 0 || isTeamDomain(domains, email)
}

// checkGuestEmail rejects guests whose email is on one of the team's
// domains.
func checkGuestEmail(app core.App, teamID, email string) error {
	if email == "" {
		return nil
	}
	domains, err := teamDomains(app, teamID)
	if err != nil {
		return err
	}
	if isTeamDomain(domains, email) {
		return api.ValidationError("Users with an email on a workspace domain cannot be added as guests")
	}
	return nil
}

// --- users.suspend and users.activate --------------------------------------

func (h *handlers) suspend(r *service.Request, b api.Body) error {
	u, err := h.setSuspended(r, b, "suspend", r.Actor.ID(), time.Now().UTC())
	if err != nil {
		return err
	}
	h.deps.Disconnect(r, []string{u.Id})
	return h.respond(r, u)
}

func (h *handlers) activate(r *service.Request, b api.Body) error {
	u, err := h.setSuspended(r, b, "activate", "", nil)
	if err != nil {
		return err
	}
	return h.respond(r, u)
}

// setSuspended sets who suspended the user and when, if the actor may take
// the action (suspend or activate) on them.
func (h *handlers) setSuspended(r *service.Request, b api.Body, action, by string, at any) (*core.Record, error) {
	id, err := b.UUID("id")
	if err != nil {
		return nil, err
	}
	return h.saveUser(r, id, action, action, func(_ core.App, u *core.Record) error {
		u.Set("suspendedById", by)
		u.Set("suspendedAt", at)
		return nil
	})
}

// --- users.requestDelete and users.delete ----------------------------------

// confusables are the characters left out of deletion codes.
var confusables = regexp.MustCompile(`(?i)[l1io0]`)

// deleteConfirmationCode is User.deleteConfirmationCode, derived from the
// user's jwtSecret.
func deleteConfirmationCode(u *core.Record) string {
	sum := md5.Sum([]byte(u.GetString("jwtSecret")))
	code := confusables.ReplaceAllString(hex.EncodeToString(sum[:]), "")
	return strings.ToUpper(code[:min(8, len(code))])
}

func (h *handlers) requestDelete(r *service.Request, _ api.Body) error {
	app := r.E.App
	if !mail.Enabled(app) {
		return errEmailDisabled()
	}
	u := r.Actor.User
	if !policy.CanUser(r.Actor, "delete", u) {
		return api.AuthorizationError()
	}
	team := r.Actor.Team
	if err := h.email(app, "ConfirmUserDeleteEmail", map[string]any{
		"to":                     u.GetString("email"),
		"language":               u.GetString("language"),
		"deleteConfirmationCode": deleteConfirmationCode(u),
		"teamName":               team.GetString("name"),
		"teamUrl":                h.teamURL(team),
	}); err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

func (h *handlers) delete(r *service.Request, b api.Body) error {
	id, err := targetID(r, b)
	if err != nil {
		return err
	}
	code, err := b.String("code")
	if err != nil {
		return err
	}
	actor := r.Actor
	var u *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if u, err = mustFindUser(tx, id); err != nil {
			return err
		}
		if !policy.CanUser(actor, "delete", u) {
			return api.AuthorizationError()
		}
		// Deleting one's own account takes the emailed code, which also
		// guards against CSRF.
		if u.Id == actor.ID() && mail.Enabled(tx) {
			if subtle.ConstantTimeCompare([]byte(code), []byte(deleteConfirmationCode(u))) != 1 {
				return api.ValidationError("The confirmation code was incorrect")
			}
		}
		return h.destroy(r, tx, u)
	})
	if err != nil {
		return err
	}
	h.deps.Disconnect(r, []string{u.Id})
	return api.OK(r.E, map[string]any{"success": true})
}

// destroy is User.destroyWithCtx: the checks and the anonymization of its
// BeforeDestroy hooks, then the soft delete with a users.delete event.
func (h *handlers) destroy(r *service.Request, tx core.App, u *core.Record) error {
	teamUsers, err := tx.CountRecords(collectionName, dbx.HashExp{"teamId": u.GetString("teamId"), "deletedAt": ""})
	if err != nil {
		return err
	}
	if teamUsers == 1 {
		return api.ValidationError("Cannot delete last user on the team, delete the workspace instead.")
	}
	if u.GetString("role") == policy.RoleAdmin {
		n, err := otherAdmins(tx, u)
		if err != nil {
			return err
		}
		if n == 0 {
			return api.ValidationError("Cannot delete account as only admin. Please make another user admin and try again.")
		}
	}
	// removeIdentifyingInfo, saved without an event, so the event does not
	// record the identifying values either.
	u.Load(map[string]any{
		"email": "", "name": "Unknown", "avatarUrl": "", "lastActiveIp": "", "lastSignedInIp": "",
		"deletedAt": time.Now().UTC(),
	})
	if err := tx.WithContext(reqctx.WithoutEvent(r.Ctx)).SaveNoValidate(u); err != nil {
		return err
	}
	return events.Record(r.Audited(reqctx.EventOptions{}), tx, h.deps.Events, u, "delete", nil)
}

func errEmailDisabled() error {
	return api.ValidationError("Email support is not set up for this instance")
}
