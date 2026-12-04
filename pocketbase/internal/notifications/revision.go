package notifications

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/revisions"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file ports RevisionCreatedNotificationsTask.
// ShareSubscriptionNotificationsTask, which NotificationsProcessor also
// schedules for revisions.create, comes with the shares port.

// changeThreshold is how many characters of the title and text a revision
// must change, from the revision before it, for its subscribers to be told.
const changeThreshold = 5

// emailWindow is how long after a user was emailed about a document they
// are not notified of its updates again.
const emailWindow = 6 * time.Hour

// revisionCreated is RevisionCreatedNotificationsTask: it subscribes the
// collaborators, notifies the users and groups mentioned since the revision
// before, whatever the size of the change, and then, when the change is
// large enough, the document's subscribers who did not see it yet.
func (t *tasks) revisionCreated(ctx context.Context, app core.App, ev events.Event) error {
	r, err := documentReaders(app, ev.DocumentID)
	if err != nil || r == nil {
		return err
	}
	rev, err := revisions.FindByID(app, ev.ModelID)
	if err != nil || rev == nil {
		return err
	}
	d := r.doc
	if err := subscribeCollaborators(ctx, app, d, ev); err != nil {
		return err
	}
	before, err := revisions.Before(app, rev)
	if err != nil {
		return err
	}

	// Mentions first, as even a small edit can add one.
	docData, err := content.DocumentData(ctx, t.content, records.JSON(d, "content"), d.GetString("state"), d.GetString("text"))
	if err != nil {
		return err
	}
	mentions := parseMentions(docData)
	if before != nil && len(mentions) > 0 {
		beforeData, err := revisions.Data(ctx, t.content, before)
		if err != nil {
			return err
		}
		mentions = newMentions(mentions, parseMentions(beforeData))
	}
	base := notification{TeamID: d.GetString("teamId"), DocumentID: d.Id, RevisionID: rev.Id}
	ns, mentioned, err := notifyDocumentMentions(ctx, app, r, ev, base, mentions)
	if err != nil {
		return err
	}

	// The subscribers are found first, as most documents have none to tell
	// and the size of the change takes the sidecar to measure.
	editor := d.GetString("lastModifiedById")
	recipients, err := subscriberRecipients(app, r, "documents.update", editor)
	if err != nil {
		return err
	}
	var updates []notification
	if len(recipients) > 0 {
		quiet, err := caughtUp(app, d)
		if err != nil {
			return err
		}
		for _, u := range recipients {
			if !mentioned[u.Id] && !quiet[u.Id] {
				n := base
				n.Event, n.UserID, n.ActorID = "documents.update", u.Id, editor
				updates = append(updates, n)
			}
		}
	}
	if len(updates) > 0 {
		changed, err := revisions.ChangedOver(ctx, t.content, before, rev, changeThreshold)
		switch {
		case refusedContent(err):
			// The sidecar answered that it cannot read a revision, so a retry
			// would fail too. Node's check throws after the mentions are
			// sent: they are still sent here, without the update.
			app.Logger().Warn("suppressing update notifications as the change could not be measured",
				"documentId", d.Id, "error", err)
		case err != nil:
			return err
		case changed:
			ns = append(ns, updates...)
		default:
			app.Logger().Info("suppressing update notifications as change has insignificant edits", "documentId", d.Id)
		}
	}
	return createNotifications(ctx, app, t.pub, ns...)
}

// refusedContent reports whether err is the sidecar refusing the content
// itself. Timeouts, rate limits and gateway errors are left for a retry.
func refusedContent(err error) bool {
	var se *content.Error
	if !errors.As(err, &se) {
		return false
	}
	switch se.Status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests:
		return false
	}
	return se.Status < http.StatusBadGateway
}

// newMentions is differenceBy(after, before, "id") for each mention type:
// the mentions in after whose id is not in before.
func newMentions(after, before []mention) []mention {
	old := map[[2]string]bool{}
	for _, m := range before {
		old[[2]string{m.Type, m.ID}] = true
	}
	return slices.DeleteFunc(after, func(m mention) bool { return old[[2]string{m.Type, m.ID}] })
}

// caughtUp returns the users who need no notification of the document's
// update: those emailed about it within emailWindow, and those who viewed
// it since it was last updated.
func caughtUp(app core.App, d *core.Record) (map[string]bool, error) {
	since := types.NowDateTime().Add(-emailWindow).String()
	var ids []string
	err := app.DB().Select("userId").From(notificationsName).
		Where(dbx.HashExp{"documentId": d.Id}).
		AndWhere(dbx.NewExp("emailedAt >= {:since}", dbx.Params{"since": since})).
		UnionAll(app.DB().Select("userId").From("views").
			Where(dbx.HashExp{"documentId": d.Id}).
			AndWhere(dbx.NewExp("updatedAt > {:updated}", dbx.Params{"updated": d.GetDateTime("updatedAt").String()})).
			Build()).
		Column(&ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}
