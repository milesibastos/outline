package notifications

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// unsubscribeDocumentNotice is QueryNotices.UnsubscribeDocument.
const unsubscribeDocumentNotice = "unsubscribe-document"

// Target is what a subscription is to: a document or every document of a
// collection. Exactly one id is set.
type Target struct {
	DocumentID   string
	CollectionID string
}

// where matches the target's subscriptions of a user to the event.
func (t Target) where(userID string) dbx.HashExp {
	if t.DocumentID != "" {
		return dbx.HashExp{"userId": userID, "event": SubscriptionType, "documentId": t.DocumentID}
	}
	return dbx.HashExp{"userId": userID, "event": SubscriptionType, "outlineCollectionId": t.CollectionID}
}

// readTarget validates the SubscriptionBody schema shared by
// subscriptions.list, info and create. The document id may be a url slug.
func readTarget(b api.Body) (Target, error) {
	if event, _, _ := api.Get[string](b, "event"); event != SubscriptionType {
		return Target{}, api.ValidationError(`event: Invalid input: expected "%s"`, SubscriptionType)
	}
	var t Target
	var err error
	if t.CollectionID, err = b.OptionalUUID("collectionId"); err != nil {
		return t, err
	}
	if b.Set("documentId") {
		if t.DocumentID, err = b.ID("documentId"); err != nil {
			return t, err
		}
	}
	switch {
	case t.CollectionID == "" && t.DocumentID == "":
		return t, api.ValidationError("body: one of collectionId or documentId is required")
	case t.CollectionID != "" && t.DocumentID != "":
		return t, api.ValidationError("body: only one of collectionId or documentId may be provided")
	}
	return t, nil
}

// loadTarget finds the document or collection the body names and authorizes
// the action on it. A missing one is the authorization error. The target
// returned holds canonical ids.
func loadTarget(r *service.Request, b api.Body, action string) (Target, error) {
	t, err := readTarget(b)
	if err != nil {
		return t, err
	}
	if t.CollectionID != "" {
		c, err := collections.Load(r, r.E.App, t.CollectionID, action, false)
		if err != nil {
			return Target{}, err
		}
		return Target{CollectionID: c.Id}, nil
	}

	// The same lookup as the documents package's load: templates are not
	// Documents in Outline.
	d, err := documents.Find(r.E.App, t.DocumentID, false)
	if err != nil {
		return Target{}, err
	}
	if d == nil || d.GetBool("template") {
		return Target{}, api.AuthorizationError()
	}
	ok, err := policy.CanDocumentRecord(r.E.App, r.Actor, d, action)
	if err != nil {
		return Target{}, err
	}
	if !ok {
		return Target{}, api.AuthorizationError()
	}
	return Target{DocumentID: d.Id}, nil
}

// liveSubscriptions is the Subscription default scope: not deleted.
var liveSubscriptions = dbx.HashExp{"deletedAt": ""}

func (h *handlers) listSubscriptions(r *service.Request, b api.Body) error {
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	t, err := loadTarget(r, b, "read")
	if err != nil {
		return err
	}
	var subs []*core.Record
	err = r.E.App.RecordQuery(subscriptionsName).AndWhere(t.where(r.Actor.ID())).AndWhere(liveSubscriptions).
		OrderBy("[[createdAt]] DESC").Offset(int64(page.Offset)).Limit(int64(page.Limit)).All(&subs)
	if err != nil {
		return err
	}
	data := make([]map[string]any, len(subs))
	for i, s := range subs {
		data[i] = present.Subscription(s)
	}
	return api.OK(r.E, map[string]any{"pagination": page.Info(), "data": data})
}

func (h *handlers) subscriptionInfo(r *service.Request, b api.Body) error {
	t, err := loadTarget(r, b, "read")
	if err != nil {
		return err
	}
	sub, err := find(r.E.App, t, r.Actor.ID(), false)
	if err != nil {
		return err
	}
	if sub == nil {
		return r.E.NoContent(http.StatusNoContent)
	}
	return api.OK(r.E, map[string]any{"data": present.Subscription(sub)})
}

func (h *handlers) createSubscription(r *service.Request, b api.Body) error {
	t, err := loadTarget(r, b, "subscribe")
	if err != nil {
		return err
	}
	sub, err := Subscribe(r.Ctx, r.E.App, t, true)
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"data": present.Subscription(sub)})
}

func (h *handlers) deleteSubscription(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		sub, err := records.FindByPk(tx, subscriptionsName, id, false)
		if err != nil {
			return err
		}
		if sub == nil {
			return api.NotFoundError()
		}
		if !policy.CanSubscription(r.Actor, sub) {
			return api.AuthorizationError()
		}
		return softDelete(r.Audited(reqctx.EventOptions{Name: "delete"}), tx, sub)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// softDelete is destroyWithCtx of a paranoid model: it sets deletedAt.
func softDelete(ctx context.Context, app core.App, sub *core.Record) error {
	sub.Set("deletedAt", types.NowDateTime())
	return app.SaveWithContext(ctx, sub)
}

// unsubscribeDocumentLink is GET subscriptions.delete, the link in document
// notification emails. It records an opt-out of the document even when the
// user is subscribed through its collection or not subscribed at all, so
// the user stops receiving its updates.
func (h *handlers) unsubscribeDocumentLink(e *core.RequestEvent) error {
	userID, err := api.QueryUUID(e, "userId")
	if err != nil {
		return err
	}
	documentID, err := api.QueryUUID(e, "documentId")
	if err != nil {
		return err
	}
	token, err := api.QueryString(e, "token")
	if err != nil {
		return err
	}
	if answered, err := auth.FollowOnClient(h.deps.Auth, e); answered {
		return err
	}
	if !h.validToken(token, urls.DocumentUnsubscribeToken(h.deps.SecretKey, userID, documentID)) {
		return e.Redirect(http.StatusFound, auth.BaseURL(h.deps.Auth, e)+"?notice=invalid-auth")
	}

	var team *core.Record
	err = e.App.RunInTransaction(func(tx core.App) error {
		user, t, err := findLinkUser(tx, userID)
		if err != nil {
			return err
		}
		team = t
		target := Target{DocumentID: documentID}
		sub, err := find(tx, target, userID, true)
		if err != nil {
			return err
		}

		// A new or refreshed opt-out is not audited. Deleting a live
		// subscription is, as the user, whose own it is.
		ctx := context.Background()
		switch {
		case sub == nil:
			if sub, err = newSubscription(tx, userID, target); err != nil {
				return err
			}
		case sub.GetDateTime("deletedAt").IsZero():
			ctx = linkContext(e, user, "delete")
		}
		return softDelete(ctx, tx, sub)
	})
	if err != nil {
		return err
	}
	return e.Redirect(http.StatusFound, auth.TeamBaseURL(e, h.deps.Auth, team)+"/home?notice="+unsubscribeDocumentNotice)
}

// find returns the user's subscription to the target, or nil. Deleted ones
// (opt-outs) are found only withDeleted.
func find(app core.App, t Target, userID string, withDeleted bool) (*core.Record, error) {
	q := app.RecordQuery(subscriptionsName).AndWhere(t.where(userID))
	if !withDeleted {
		q.AndWhere(liveSubscriptions)
	}
	sub := &core.Record{}
	if err := q.Limit(1).One(sub); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return sub, nil
}

// newSubscription returns an unsaved subscription of the user to the target.
func newSubscription(app core.App, userID string, t Target) (*core.Record, error) {
	sub, err := records.NewIn(app, subscriptionsName)
	if err != nil {
		return nil, err
	}
	sub.Load(map[string]any{
		"userId": userID, "documentId": t.DocumentID,
		"outlineCollectionId": t.CollectionID, "event": SubscriptionType,
	})
	return sub, nil
}

// Subscribe is subscriptionCreator: it subscribes the actor on ctx (see
// reqctx.WithActor) to the target's document updates, and returns the
// subscription. A new subscription is audited as subscriptions.create. An
// existing one is touched (updatedAt). One the user deleted, which records
// that they opted out, is restored only with resubscribe; event processors
// pass false so that a prior unsubscribe is respected. It returns an error
// when the target does not name exactly one document or collection, or when
// ctx carries no actor.
func Subscribe(ctx context.Context, app core.App, t Target, resubscribe bool) (*core.Record, error) {
	if (t.DocumentID == "") == (t.CollectionID == "") {
		return nil, errors.New("notifications: a subscription target needs exactly one of DocumentID or CollectionID")
	}
	actor, ok := reqctx.ActorFrom(ctx)
	if !ok || actor.UserID == "" {
		return nil, errors.New("notifications: Subscribe needs an actor on the context")
	}
	audited := reqctx.WithEvent(ctx, reqctx.EventOptions{Name: "create"})
	var sub *core.Record
	err := app.RunInTransaction(func(tx core.App) error {
		var err error
		if sub, err = find(tx, t, actor.UserID, true); err != nil {
			return err
		}
		switch {
		case sub == nil:
			if sub, err = newSubscription(tx, actor.UserID, t); err != nil {
				return err
			}
			return tx.SaveWithContext(audited, sub)
		case resubscribe && !sub.GetDateTime("deletedAt").IsZero():
			// restoreWithCtx, audited as a create.
			sub.Set("deletedAt", "")
			return tx.SaveNoValidateWithContext(audited, sub)
		default:
			// ON CONFLICT DO UPDATE SET updatedAt: saving touches the
			// autodate, unaudited.
			return tx.SaveNoValidateWithContext(reqctx.WithoutEvent(ctx), sub)
		}
	})
	return sub, err
}
