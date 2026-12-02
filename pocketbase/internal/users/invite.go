package users

import (
	"net/http"
	"slices"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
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

	var sent, unsent []Invite
	var users []*core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		sent, unsent, users, err = h.inviteUsers(r, tx, invites, suppressEmail)
		return err
	})
	if err != nil {
		return err
	}
	presented := make([]map[string]any, len(users))
	for i, u := range users {
		presented[i] = present.UserWith(u, present.UserOptions{IncludeEmail: policy.CanUser(r.Actor, "readEmail", u)})
	}
	return api.OK(r.E, map[string]any{"data": map[string]any{
		"sent":   nonNil(sent),
		"unsent": nonNil(unsent),
		"users":  presented,
	}})
}

func nonNil(invites []Invite) []Invite {
	if invites == nil {
		return []Invite{}
	}
	return invites
}

// inviteUsers is userInviter: it creates a user for each invite whose email
// is new to the team, and emails them unless suppressEmail.
func (h *handlers) inviteUsers(r *service.Request, tx core.App, invites []Invite, suppressEmail bool) (sent, unsent []Invite, users []*core.Record, err error) {
	actor := r.Actor
	if slices.ContainsFunc(invites, func(i Invite) bool { return i.Role == policy.RoleGuest }) && !policy.CanAddGuest(actor) {
		return nil, nil, nil, api.AuthorizationError()
	}

	// Drop empty and obvious non-emails, lowercase, and drop duplicates.
	var normalized []Invite
	seen := map[string]bool{}
	for _, inv := range invites {
		if strings.TrimSpace(inv.Email) == "" || !strings.Contains(inv.Email, "@") {
			continue
		}
		inv.Email = strings.ToLower(inv.Email)
		if !seen[inv.Email] {
			seen[inv.Email] = true
			normalized = append(normalized, inv)
		}
	}
	teamID := actor.TeamID()
	if !policy.CanUpdateTeam(actor) {
		for _, inv := range normalized {
			allowed, err := isDomainAllowed(tx, teamID, inv.Email)
			if err != nil {
				return nil, nil, nil, err
			}
			if !allowed {
				return nil, nil, nil, errDomainNotAllowed()
			}
		}
	}

	// Existing users of the team are not invited again.
	emails := make([]any, len(normalized))
	for i, inv := range normalized {
		emails[i] = inv.Email
	}
	var existing []string
	if len(emails) > 0 {
		err = tx.DB().Select("lower(email)").From(collectionName).
			Where(dbx.HashExp{"teamId": teamID, "deletedAt": ""}).AndWhere(dbx.In("lower(email)", emails...)).Column(&existing)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	for _, inv := range normalized {
		if slices.Contains(existing, inv.Email) {
			unsent = append(unsent, inv)
		} else {
			sent = append(sent, inv)
		}
	}
	for _, inv := range sent {
		if inv.Role != policy.RoleGuest {
			continue
		}
		onDomain, err := isTeamDomain(tx, teamID, inv.Email)
		if err != nil {
			return nil, nil, nil, err
		}
		if onDomain {
			return nil, nil, nil, api.ValidationError("Users with an email on a workspace domain cannot be added as guests")
		}
	}

	c, err := tx.FindCachedCollectionByNameOrId(collectionName)
	if err != nil {
		return nil, nil, nil, err
	}
	team := actor.Team
	for _, inv := range sent {
		u := records.New(c)
		u.Load(map[string]any{
			"teamId":      teamID,
			"name":        inv.Name,
			"email":       inv.Email,
			"role":        inviteRole(actor, inv.Role),
			"invitedById": actor.ID(),
			"language":    h.defaultLanguage(),
		})
		if !suppressEmail {
			u.Set("flags", map[string]int{flagInviteSent: 1})
		}
		if err := validateName(inv.Name); err != nil {
			return nil, nil, nil, err
		}
		if err := tx.SaveWithContext(r.Audited(userEvent(u, "invite")), u); err != nil {
			return nil, nil, nil, err
		}
		users = append(users, u)
		if !suppressEmail {
			if err := h.email(tx, "InviteEmail", map[string]any{
				"to":         inv.Email,
				"language":   u.GetString("language"),
				"name":       inv.Name,
				"actorName":  actor.User.GetString("name"),
				"actorEmail": actor.User.GetString("email"),
				"teamName":   team.GetString("name"),
				"teamUrl":    h.teamURL(team),
			}); err != nil {
				return nil, nil, nil, err
			}
		}
	}
	return sent, unsent, users, nil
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
		f := flags(u)
		if f[flagInviteSent] > maxInviteResends {
			return api.ValidationError("This invite has been sent too many times")
		}
		team := actor.Team
		if err := h.email(tx, "InviteEmail", map[string]any{
			"to":         u.GetString("email"),
			"language":   u.GetString("language"),
			"name":       u.GetString("name"),
			"actorName":  actor.User.GetString("name"),
			"actorEmail": actor.User.GetString("email"),
			"teamName":   team.GetString("name"),
			"teamUrl":    h.teamURL(team),
		}); err != nil {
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
