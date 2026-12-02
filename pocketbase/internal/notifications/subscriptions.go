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
	"github.com/milesibastos/outline/pocketbase/internal/collections"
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
// subscriptions.list, info and create.
func readTarget(b api.Body) (event string, documentID, collectionID string, err error) {
	if event, _, _ = api.Get[string](b, "event"); event != SubscriptionType {
		return "", "", "", api.ValidationError(`event: Invalid input: expected "%s"`, SubscriptionType)
	}
	if collectionID, err = b.OptionalUUID("collectionId"); err != nil {
		return
	}
	if b.Set("documentId") {
		if documentID, err = b.ID("documentId"); err != nil {
			return
		}
	}
	switch {
	case collectionID == "" && documentID == "":
		err = api.ValidationError("body: one of collectionId or documentId is required")
	case collectionID != "" && documentID != "":
		err = api.ValidationError("body: only one of collectionId or documentId may be provided")
	}
	return
}

// loadTarget finds the document or collection the body names and authorizes
// the action on it. A missing one is the authorization error.
func loadTarget(r *service.Request, b api.Body, action string) (Target, error) {
	_, documentID, collectionID, err := readTarget(b)
	if err != nil {
		return Target{}, err
	}
	if collectionID != "" {
		c, err := collections.Load(r, r.E.App, collectionID, action, false)
		if err != nil {
			return Target{}, err
		}
		return Target{CollectionID: c.Id}, nil
	}
	d, err := records.FindByPk(r.E.App, "documents", documentID, false)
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
		sub, err := tx.FindFirstRecordByFilter(subscriptionsName, "id = {:id} && deletedAt = ''", dbx.Params{"id": id})
		if err != nil {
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
	q := e.Request.URL.Query()
	userID, ok := urls.CanonicalUUID(q.Get("userId"))
	if !ok {
		return api.ValidationError("userId: Invalid UUID")
	}
	documentID, ok := urls.CanonicalUUID(q.Get("documentId"))
	if !ok {
		return api.ValidationError("documentId: Invalid UUID")
	}
	token := q.Get("token")
	if token == "" {
		return api.ValidationError("token: Invalid input: expected string, received undefined")
	}
	if followOnClient(e) {
		return nil
	}
	if !safeEqual(DocumentUnsubscribeToken(h.deps.SecretKey, userID, documentID), token) {
		return e.Redirect(http.StatusFound, h.baseURL(e)+"?notice=invalid-auth")
	}

	var user *core.Record
	err := e.App.RunInTransaction(func(tx core.App) error {
		var err error
		if user, err = tx.FindRecordById("users", userID); err != nil {
			return api.NotFoundError()
		}
		t := Target{DocumentID: documentID}
		sub, err := find(tx, t, userID, true)
		switch {
		case err != nil:
			return err
		case sub == nil:
			// Saved without the context, so it is not audited.
			c, err := tx.FindCachedCollectionByNameOrId(subscriptionsName)
			if err != nil {
				return err
			}
			sub = records.New(c)
			sub.Load(map[string]any{"userId": userID, "documentId": documentID, "event": SubscriptionType})
			return softDelete(context.Background(), tx, sub)
		case !sub.GetDateTime("deletedAt").IsZero():
			return softDelete(context.Background(), tx, sub)
		default:
			// The subscription is the user's own, which the delete policy
			// allows.
			return softDelete(linkContext(e, user, "delete"), tx, sub)
		}
	})
	if err != nil {
		return err
	}
	teamURL, err := h.teamURL(e, user)
	if err != nil {
		return err
	}
	return e.Redirect(http.StatusFound, teamURL+"/home?notice="+unsubscribeDocumentNotice)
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

// Subscribe is subscriptionCreator: it subscribes the actor on ctx (see
// reqctx.WithActor) to the target's document updates, and returns the
// subscription. A new subscription is audited as subscriptions.create. An
// existing one is touched (updatedAt). One the user deleted, which records
// that they opted out, is restored only with resubscribe; event processors
// pass false so that a prior unsubscribe is respected.
func Subscribe(ctx context.Context, app core.App, t Target, resubscribe bool) (*core.Record, error) {
	actor, _ := reqctx.ActorFrom(ctx)
	audited := reqctx.WithEvent(ctx, reqctx.EventOptions{Name: "create"})
	var sub *core.Record
	err := app.RunInTransaction(func(tx core.App) error {
		var err error
		if sub, err = find(tx, t, actor.UserID, true); err != nil {
			return err
		}
		if sub == nil {
			c, err := tx.FindCachedCollectionByNameOrId(subscriptionsName)
			if err != nil {
				return err
			}
			sub = records.New(c)
			sub.Load(map[string]any{
				"userId": actor.UserID, "documentId": t.DocumentID,
				"outlineCollectionId": t.CollectionID, "event": SubscriptionType,
			})
			return tx.SaveWithContext(audited, sub)
		}
		if resubscribe && !sub.GetDateTime("deletedAt").IsZero() {
			// restoreWithCtx, audited as a create.
			sub.Set("deletedAt", "")
			return tx.SaveWithContext(audited, sub)
		}
		// ON CONFLICT DO UPDATE SET updatedAt: saving touches the autodate.
		return tx.SaveWithContext(reqctx.WithoutEvent(ctx), sub)
	})
	return sub, err
}
