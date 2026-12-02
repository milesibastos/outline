package oauth

import (
	"context"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Audited are the collections the endpoints here write with audit events.
var Audited = []string{ClientsCollection, AuthenticationsCollection}

// Register binds the client validators, the hooks that delete copied
// logos, the oauthClients.* and oauthAuthentications.* endpoints, the
// /oauth routes with the discovery documents and, when q is not nil, the
// logo upload task and the event processors that revoke grants. deps must
// already have its defaults applied (service.Deps.WithDefaults); cfg gets
// its defaults here.
func Register(app core.App, deps service.Deps, cfg Config, q *jobs.Queue) {
	app.OnRecordValidate(ClientsCollection).BindFunc(func(e *core.RecordEvent) error {
		if err := validateClient(Client{e.Record}, changedFields(e.Record)); err != nil {
			return err
		}
		return e.Next()
	})

	// The IsScope validator of OAuthAuthentication and
	// OAuthAuthorizationCode. Like the other validators it only checks a
	// changed scope, so a grant with an older scope can still be revoked.
	app.OnRecordValidate(AuthenticationsCollection, CodesCollection).BindFunc(func(e *core.RecordEvent) error {
		if !changedFields(e.Record)("scope") {
			return e.Next()
		}
		var scope []string
		_ = e.Record.UnmarshalJSONField("scope", &scope)
		for _, s := range scope {
			if !auth.IsValidScope(s, true) {
				return api.ValidationError("Scope must be a valid API scope (scope)")
			}
		}
		return e.Next()
	})

	if cfg.Storage == nil {
		cfg.Storage = files.NewStorage(app, files.ConfigFromEnv().KeyPrefix)
	}
	h := &handlers{deps: deps, cfg: cfg.withDefaults()}
	h.bindLogoHooks(app)
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, h.routes())
		h.bindRoutes(se.Router)
		return se.Next()
	})
	if q != nil {
		jobs.Define(q, UploadLogoTask, jobs.TaskOptions{MaxAttempts: 2, Priority: jobs.PriorityBackground}, h.uploadLogo)
		RegisterProcessors(q)
	}
}

// RegisterProcessors registers OAuthClientDeletedProcessor and
// OAuthClientUnpublishedProcessor, which revoke the grants of a deleted
// client, and of an unpublished one outside its workspace, and
// TeamUpdatedProcessor with RevokeDynamicOAuthClientsTask, which revoke the
// grants of MCP clients when a workspace turns MCP off.
func RegisterProcessors(q *jobs.Queue) {
	registerMCPRevocation(q)

	q.Processor("OAuthClientDeletedProcessor", []string{"oauthClients.delete"},
		func(_ context.Context, app core.App, ev events.Event) error {
			_, err := revokeGrants(app, dbx.HashExp{"oauthClientId": ev.ModelID})
			return err
		})

	q.Processor("OAuthClientUnpublishedProcessor", []string{"oauthClients.update"},
		func(_ context.Context, app core.App, ev events.Event) error {
			if ev.Changes == nil || ev.Changes.Previous["published"] != true || ev.Changes.Attributes["published"] != false {
				return nil
			}
			c, err := app.FindRecordById(ClientsCollection, ev.ModelID)
			if err != nil {
				return err
			}
			team := c.GetString("teamId")
			if team == "" {
				return nil
			}

			// Users outside the client's workspace lose access.
			_, err = revokeGrants(app, dbx.And(
				dbx.HashExp{"oauthClientId": c.Id},
				dbx.NewExp("[[userId]] NOT IN (SELECT [[id]] FROM {{users}} WHERE [[teamId]] = {:team} AND [[deletedAt]] = '')", dbx.Params{"team": team}),
			))
			return err
		})
}

// revokeGrantsAndCodes revokes the authentications matching where and
// deletes the authorization codes matching it, in one transaction, and
// returns how many it revoked and deleted.
func revokeGrantsAndCodes(app core.App, where dbx.Expression) (int64, error) {
	var count int64
	err := app.RunInTransaction(func(tx core.App) error {
		authentications, err := revokeGrants(tx, where)
		if err != nil {
			return err
		}
		res, err := tx.NonconcurrentDB().Delete(CodesCollection, where).Execute()
		if err != nil {
			return err
		}
		codes, err := res.RowsAffected()
		count = authentications + codes
		return err
	})
	return count, err
}

// revokeGrants soft deletes the live oauth_authentications matching where,
// as OAuthAuthentication.destroy does, without hooks or events, and returns
// how many it revoked. The update is atomic, so of concurrent requests
// revoking one grant only one revokes it.
func revokeGrants(app core.App, where dbx.Expression) (int64, error) {
	res, err := app.NonconcurrentDB().Update(AuthenticationsCollection,
		dbx.Params{"deletedAt": types.NowDateTime().String()},
		dbx.And(where, dbx.HashExp{"deletedAt": ""})).Execute()
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
