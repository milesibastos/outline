package shares

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// subscriptionNotificationsTask is ShareSubscriptionNotificationsTask's
// name. Node schedules it from NotificationsProcessor on revisions.create;
// here it is a processor of that event.
const subscriptionNotificationsTask = "ShareSubscriptionNotificationsTask"

// notifyInterval is how often one subscription is emailed at most.
const notifyInterval = 6 * time.Hour

// RegisterTasks registers ShareSubscriptionNotificationsTask on q: the
// confirmed subscribers of a public share are emailed when a document of
// it gets a new revision.
func RegisterTasks(q *jobs.Queue, cfg auth.Config) {
	q.Processor(subscriptionNotificationsTask, []string{"revisions.create"}, func(_ context.Context, app core.App, ev events.Event) error {
		return notifySubscribers(app, cfg, ev)
	})
}

// notifySubscribers is ShareSubscriptionNotificationsTask.perform.
func notifySubscribers(app core.App, cfg auth.Config, ev events.Event) error {
	doc, err := app.FindRecordById("documents", ev.DocumentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	// A subscription scoped to this document or any ancestor covers the
	// update.
	parents, err := parentDocumentIDs(app, doc)
	if err != nil {
		return err
	}
	scope := list.ToInterfaceSlice(append([]string{doc.Id}, parents...))

	// The active subscriptions, of published shares that allow them.
	var subs []*core.Record
	err = app.RecordQuery(subscriptionsName).
		Select(subscriptionsName+".*").
		InnerJoin(sharesName, dbx.NewExp("[["+sharesName+".id]] = [["+subscriptionsName+".shareId]]")).
		AndWhere(dbx.In(subscriptionsName+".documentId", scope...)).
		AndWhere(dbx.NewExp("[[" + subscriptionsName + ".confirmedAt]] != ''")).
		AndWhere(dbx.HashExp{
			subscriptionsName + ".unsubscribedAt": "",
			sharesName + ".published":             true,
			sharesName + ".revokedAt":             "",
			sharesName + ".allowSubscriptions":    true,
		}).
		OrderBy(subscriptionsName + ".createdAt").
		All(&subs)
	if err != nil {
		return err
	}

	// Grouped by share, so each share's reach is checked once.
	var shareIDs []string
	byShare := map[string][]*core.Record{}
	for _, sub := range subs {
		id := sub.GetString("shareId")
		if byShare[id] == nil {
			shareIDs = append(shareIDs, id)
		}
		byShare[id] = append(byShare[id], sub)
	}
	for _, shareID := range shareIDs {
		// Only when the share serves the updated document to an anonymous
		// visitor: the document may since have become a draft, moved out of
		// the shared tree, or had sharing turned off around it.
		p, err := LoadPublic(app, shareID, doc.GetString("teamId"), doc.Id)
		if err != nil {
			// The share's API errors mean it does not serve the document;
			// any other error is returned so the event is retried, and the
			// subscribers emailed meanwhile are throttled then.
			var apiErr *api.Error
			if errors.As(err, &apiErr) {
				continue
			}
			return err
		}
		shareURL := CanonicalURL(cfg, p.Share, p.Team)
		if doc.Id != p.Share.GetString("documentId") {
			shareURL = strings.TrimSuffix(shareURL, "/") + urls.DocumentPath(doc.GetString("title"), doc.GetString("urlId"))
		}
		for _, sub := range byShare[shareID] {
			if last := sub.GetDateTime("lastNotifiedAt"); !last.IsZero() && time.Since(last.Time()) < notifyInterval {
				app.Logger().Info("suppressing share subscription notification as recently notified", "shareSubscriptionId", sub.Id)
				continue
			}
			err := mail.Schedule(app, &mail.ShareDocumentUpdatedEmail{
				Recipient:           mail.Recipient{To: sub.GetString("email")},
				ShareSubscriptionID: sub.Id,
				DocumentTitle:       content.DisplayTitle(doc),
				ShareURL:            shareURL,
				RevisionID:          ev.ModelID,
			})
			if err != nil {
				return err
			}
			// Only lastNotifiedAt is written, as Sequelize saves only changed
			// fields: saving the record loaded above would undo an
			// unsubscribe made meanwhile.
			now := types.NowDateTime().String()
			_, err = app.NonconcurrentDB().Update(subscriptionsName,
				dbx.Params{"lastNotifiedAt": now, "updatedAt": now}, dbx.HashExp{"id": sub.Id}).Execute()
			if err != nil {
				return err
			}
		}
	}
	return nil
}
