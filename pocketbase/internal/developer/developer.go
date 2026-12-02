// Package developer ports the development-only endpoints of
// server/routes/api/developer: developer.create_test_users and
// developer.create_test_notifications, which fill a workspace with sample
// users and notifications.
//
// The Node server refuses them unless NODE_ENV is "development"; here they
// are only registered then, so other environments answer 404.
//
// Differences from the Node server:
//   - Sample notifications link documents of the actor's workspace only;
//     Node picks any 25 documents in the database.
//   - Test users get lastActiveAt and lastActiveIp, but not the client
//     flags (desktop, mobile) that User.updateActiveAt also sets from the
//     request's user agent.
package developer

import (
	"encoding/json"
	"math/rand/v2"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/users"
	"github.com/milesibastos/outline/pocketbase/records"
)

// maxCount caps how many records one request creates.
const maxCount = 100

// testNotificationEvents are the notification events
// developer.create_test_notifications picks from.
var testNotificationEvents = []string{
	"documents.update", "comments.create", "documents.mentioned", "comments.mentioned", "documents.add_user",
}

// Register binds the developer.* endpoints when environment (NODE_ENV) is
// "development". deps must have its defaults filled
// (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps, environment string) {
	if environment != "development" {
		return
	}
	h := &handlers{deps: deps}
	routes := []service.Route{
		{Name: "developer.create_test_users", Fn: h.createTestUsers},
		{Name: "developer.create_test_notifications", Fn: h.createTestNotifications},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

type handlers struct {
	deps service.Deps
}

// count reads the count field like z.coerce.number().prefault(10): a
// number or numeric string, 10 when missing, at most maxCount used.
func count(b api.Body) (int, error) {
	raw, ok, err := api.Get[json.Number](b, "count")
	if err != nil || !ok {
		return 10, err
	}
	n, err := raw.Int64()
	if err != nil || n < 0 {
		return 0, api.ValidationError("count: must be a non-negative integer")
	}
	return int(min(n, maxCount)), nil
}

// --- developer.create_test_users -------------------------------------------

func (h *handlers) createTestUsers(r *service.Request, b api.Body) error {
	n, err := count(b)
	if err != nil {
		return err
	}
	invites := make([]users.Invite, n)
	for i := range invites {
		rando := security.RandomString(10)
		invites[i] = users.Invite{Email: rando + "@example.com", Name: rando[:5] + " Tester", Role: policy.RoleMember}
	}
	r.E.App.Logger().Info("Creating test users", "count", n)

	var created []*core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		invited, err := users.InviteUsers(r, tx, h.deps, invites)
		if err != nil {
			return err
		}
		created = invited
		// Invites become active users, as with user.updateActiveAt(ctx, true),
		// which saves without hooks.
		now, ip := types.NowDateTime(), r.E.RealIP()
		for _, u := range created {
			u.Set("lastActiveAt", now)
			u.Set("lastActiveIp", ip)
			if err := tx.UnsafeWithoutHooks().Save(u); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	data := make([]map[string]any, len(created))
	for i, u := range created {
		data[i] = present.User(u)
	}
	return api.OK(r.E, map[string]any{"data": map[string]any{"users": data}})
}

// --- developer.create_test_notifications -----------------------------------

func (h *handlers) createTestNotifications(r *service.Request, b api.Body) error {
	n, err := count(b)
	if err != nil {
		return err
	}
	app, teamID, userID := r.E.App, r.Actor.TeamID(), r.Actor.ID()

	// Up to 25 live documents and other users of the workspace.
	teamIDs := func(table string, where dbx.Expression) (ids []string, err error) {
		err = app.DB().Select("id").From(table).
			Where(dbx.HashExp{"teamId": teamID, "deletedAt": ""}).AndWhere(where).Limit(25).Column(&ids)
		return ids, err
	}
	documentIDs, err := teamIDs("documents", nil)
	if err != nil {
		return err
	}
	actorIDs, err := teamIDs("users", dbx.Not(dbx.HashExp{"id": userID}))
	if err != nil {
		return err
	}
	if len(actorIDs) == 0 {
		actorIDs = []string{userID}
	}

	created := make([]*core.Record, n)
	err = app.RunInTransaction(func(tx core.App) error {
		c, err := tx.FindCachedCollectionByNameOrId("notifications")
		if err != nil {
			return err
		}
		ctx := r.Audited(reqctx.EventOptions{Name: "create"})
		for i := range created {
			rec := records.New(c)
			rec.Load(map[string]any{
				"event":   randomElement(testNotificationEvents),
				"userId":  userID,
				"actorId": randomElement(actorIDs),
				"teamId":  teamID,
			})
			if len(documentIDs) > 0 {
				rec.Set("documentId", randomElement(documentIDs))
			}
			if err := tx.SaveWithContext(ctx, rec); err != nil {
				return err
			}
			created[i] = rec
		}
		return nil
	})
	if err != nil {
		return err
	}
	app.Logger().Info("Creating test notifications", "count", n)

	data, err := r.Present.Notifications(r.Ctx, r.Actor, created)
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"data": map[string]any{"notifications": data}})
}

func randomElement(list []string) string {
	return list[rand.IntN(len(list))]
}
