package users

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// InviteUsers is userInviter for other ported endpoints, such as
// developer.create_test_users: it creates a user in the actor's team for
// each new email and schedules their invite emails, inside tx. It returns
// the users it created.
func InviteUsers(r *service.Request, tx core.App, deps service.Deps, invites []Invite) ([]*core.Record, error) {
	res, err := (&handlers{deps: deps}).inviteUsers(r, tx, invites, false)
	return res.users, err
}
