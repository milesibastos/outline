package service

import (
	"context"
	"net/http"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/records"
)

// TaskRequest is the Request of a background task or event processor that
// acts as the user actorID, as Node's createContext({ user, ip }): its
// writes are audited for the user, from ip. It is nil when the user is not
// found, deleted users only being found withDeleted. E holds the app and an
// empty request, as nothing is sent back.
func TaskRequest(ctx context.Context, app core.App, d Deps, actorID, ip string, withDeleted bool) (*Request, error) {
	user, err := records.FindByPk(app, "users", actorID, withDeleted)
	if err != nil || user == nil {
		return nil, err
	}
	team, err := app.FindRecordById("teams", user.GetString("teamId"))
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	if err != nil {
		return nil, err
	}
	e := &core.RequestEvent{App: app}
	e.Request = req
	return &Request{
		E:       e,
		Actor:   policy.NewActor(user, team),
		Ctx:     reqctx.WithActor(ctx, reqctx.Actor{UserID: user.Id, TeamID: team.Id, IP: ip}),
		Present: &present.Presenter{App: app, Content: d.Content},
	}, nil
}
