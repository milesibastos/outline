package users

import (
	"net/http"
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

const (
	// maxInvitesPerRequest is UserValidation.maxInvitesPerRequest.
	maxInvitesPerRequest = 20

	// flagInviteSent is UserFlag.InviteSent, how many invites were emailed.
	flagInviteSent = "inviteSent"

	// maxInviteResends is how often an invite can be sent again.
	maxInviteResends = 2
)

// Invite is one invitation of users.invite.
type Invite struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	Role  string `json:"role"`
}

func (h *handlers) invite(r *service.Request, b api.Body) error {
	invites, ok, err := api.Get[[]Invite](b, "invites")
	if err != nil {
		return err
	}
	if !ok {
		return api.ValidationError("invites: Required")
	}
	for i, inv := range invites {
		if !validEmail(inv.Email) {
			return api.ValidationError("invites.%d.email: Invalid email address", i)
		}
		if !slices.Contains(roles, inv.Role) {
			return api.ValidationError("invites.%d.role: Invalid option", i)
		}
	}
	suppressEmail, err := b.Bool("suppressEmail", false)
	if err != nil {
		return err
	}
	if len(invites) > maxInvitesPerRequest {
		return api.ValidationError("You can only invite up to %d users at a time", maxInvitesPerRequest)
	}
	if !policy.CanInviteUser(r.Actor) {
		return api.AuthorizationError()
	}

	var res inviteResult
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		res, err = h.inviteUsers(r, tx, invites, suppressEmail)
		return err
	})
	if err != nil {
		return err
	}
	users := make([]map[string]any, len(res.users))
	for i, u := range res.users {
		users[i] = present.UserWith(u, present.UserOptions{IncludeEmail: policy.CanUser(r.Actor, "readEmail", u)})
	}
	return api.OK(r.E, map[string]any{"data": map[string]any{"sent": res.sent, "unsent": res.unsent, "users": users}})
}

// inviteResult is what userInviter returns.
type inviteResult struct {
	sent, unsent []Invite
	users        []*core.Record
}

// inviteUsers is userInviter: it creates a user for each invite whose email
// is new to the team, and emails them unless suppressEmail.
func (h *handlers) inviteUsers(r *service.Request, tx core.App, invites []Invite, suppressEmail bool) (inviteResult, error) {
	res := inviteResult{sent: []Invite{}, unsent: []Invite{}}
	actor := r.Actor
	if slices.ContainsFunc(invites, func(i Invite) bool { return i.Role == policy.RoleGuest }) && !policy.CanAddGuest(actor) {
		return res, api.AuthorizationError()
	}

	// Drop empty and obvious non-emails, lowercase, and drop duplicates.
	var normalized []Invite
	emails := []any{}
	for _, inv := range invites {
		if strings.TrimSpace(inv.Email) == "" || !strings.Contains(inv.Email, "@") {
			continue
		}
		inv.Email = strings.ToLower(inv.Email)
		if !slices.Contains(emails, any(inv.Email)) {
			emails = append(emails, inv.Email)
			normalized = append(normalized, inv)
		}
	}
	teamID := actor.TeamID()
	domains, err := teamDomains(tx, teamID)
	if err != nil {
		return res, err
	}
	if !policy.CanUpdateTeam(actor) {
		for _, inv := range normalized {
			if !isDomainAllowed(domains, inv.Email) {
				return res, errDomainNotAllowed()
			}
		}
	}

	// Existing users of the team are not invited again.
	var existing []string
	if len(emails) > 0 {
		err = tx.DB().Select("lower(email)").From(collectionName).
			Where(dbx.HashExp{"teamId": teamID, "deletedAt": ""}).AndWhere(dbx.In("lower(email)", emails...)).Column(&existing)
		if err != nil {
			return res, err
		}
	}
	for _, inv := range normalized {
		if slices.Contains(existing, inv.Email) {
			res.unsent = append(res.unsent, inv)
			continue
		}
		if inv.Role == policy.RoleGuest && isTeamDomain(domains, inv.Email) {
			return res, api.ValidationError("Users with an email on a workspace domain cannot be added as guests")
		}
		res.sent = append(res.sent, inv)
	}

	// Like the User model's validation, names are checked only for the
	// users that are created, and before any of them is.
	for _, inv := range res.sent {
		if err := validateName(inv.Name); err != nil {
			return res, err
		}
	}

	c, err := tx.FindCachedCollectionByNameOrId(collectionName)
	if err != nil {
		return res, err
	}
	for _, inv := range res.sent {
		u := records.New(c)
		u.Load(map[string]any{
			"teamId":      teamID,
			"name":        inv.Name,
			"email":       inv.Email,
			"role":        inviteRole(actor, inv.Role),
			"invitedById": actor.ID(),
			"language":    h.deps.Auth.Language(),
		})
		if !suppressEmail {
			u.Set("flags", map[string]int{flagInviteSent: 1})
		}
		if err := tx.WithContext(r.Audited(reqctx.EventOptions{Name: "invite"})).Save(u); err != nil {
			return res, err
		}
		res.users = append(res.users, u)
		if !suppressEmail {
			if err := h.inviteEmail(tx, actor, u); err != nil {
				return res, err
			}
		}
	}
	return res, nil
}

// inviteEmail schedules the InviteEmail to u from the actor.
func (h *handlers) inviteEmail(tx core.App, actor *policy.Actor, u *core.Record) error {
	return h.email(tx, "InviteEmail", map[string]any{
		"to":         u.GetString("email"),
		"language":   u.GetString("language"),
		"name":       u.GetString("name"),
		"actorName":  actor.User.GetString("name"),
		"actorEmail": actor.User.GetString("email"),
		"teamName":   actor.Team.GetString("name"),
		"teamUrl":    h.teamURL(actor.Team),
	})
}

// inviteRole is the role an invitee gets: guests stay guests, only admins
// invite admins, and viewers only invite viewers.
func inviteRole(actor *policy.Actor, role string) string {
	switch {
	case role == policy.RoleGuest:
		return policy.RoleGuest
	case actor.IsAdmin() && role == policy.RoleAdmin:
		return policy.RoleAdmin
	case actor.IsViewer() || role == policy.RoleViewer:
		return policy.RoleViewer
	}
	return policy.RoleMember
}

func errDomainNotAllowed() error {
	return &api.Error{Status: http.StatusForbidden, ID: "domain_not_allowed", Message: "The domain is not allowed for this workspace"}
}

// --- users.resendInvite ----------------------------------------------------

func (h *handlers) resendInvite(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	actor := r.Actor
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		u, err := findUser(tx, id)
		if err != nil {
			return err
		}
		if !policy.CanUser(actor, "resendInvite", u) {
			return api.AuthorizationError()
		}
		f := jsonObject[int](u, "flags")
		if f[flagInviteSent] > maxInviteResends {
			return api.ValidationError("This invite has been sent too many times")
		}
		if err := h.inviteEmail(tx, actor, u); err != nil {
			return err
		}
		f[flagInviteSent]++
		u.Set("flags", f)
		// Saved without an event, as user.save.
		return tx.Save(u)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}
