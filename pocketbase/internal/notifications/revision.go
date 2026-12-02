package notifications

import (
	"context"
	"time"
	"unicode/utf16"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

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
	var beforeData content.Data
	if before != nil {
		if beforeData, err = t.prosemirror(ctx, before, ""); err != nil {
			return err
		}
	}

	// Mentions first, as even a small edit can add one.
	docData, err := t.prosemirror(ctx, d, d.GetString("state"))
	if err != nil {
		return err
	}
	var ns []notification
	notify := func(event, userID, actorID, groupID string) {
		ns = append(ns, notification{
			Event: event, UserID: userID, ActorID: actorID, GroupID: groupID,
			TeamID: d.GetString("teamId"), DocumentID: d.Id, RevisionID: rev.Id,
		})
	}
	mentioned, err := notifyDocumentMentions(ctx, app, r, ev,
		newMentions(parseMentions(docData), parseMentions(beforeData)), notify)
	if err != nil {
		return err
	}

	if changed, err := t.changedOver(ctx, before, beforeData, rev); err != nil {
		return err
	} else if !changed {
		app.Logger().Info("suppressing update notifications as change has insignificant edits", "documentId", d.Id)
		return createNotifications(ctx, app, t.pub, ns...)
	}

	editor := d.GetString("lastModifiedById")
	recipients, err := subscriberRecipients(app, r, "documents.update", editor)
	if err != nil {
		return err
	}
	quiet, err := caughtUp(app, d)
	if err != nil {
		return err
	}
	for _, u := range recipients {
		if !mentioned[u.Id] && !quiet[u.Id] {
			notify("documents.update", u.Id, editor, "")
		}
	}
	return createNotifications(ctx, app, t.pub, ns...)
}

// prosemirror is DocumentHelper.toProsemirror for a document or a
// revision: its stored content, else its Y.js state, else its text parsed.
func (t *tasks) prosemirror(ctx context.Context, rec *core.Record, state string) (content.Data, error) {
	var stored content.Data
	if !records.IsNull(rec, "content") {
		stored = content.Data(rec.GetString("content"))
	}
	return content.DocumentData(ctx, t.content, stored, state, rec.GetString("text"))
}

// newMentions is differenceBy(after, before, "id"): the mentions in after
// whose id is not in before.
func newMentions(after, before []mention) []mention {
	old := map[string]bool{}
	for _, m := range before {
		old[m.ID] = true
	}
	var out []mention
	for _, m := range after {
		if !old[m.ID] {
			out = append(out, m)
		}
	}
	return out
}

// changedOver is DocumentHelper.isChangeOverThreshold: whether the title
// and plain text of the revision differ from the one before by more than
// changeThreshold edits. There is no change to tell of without a revision
// before.
func (t *tasks) changedOver(ctx context.Context, before *core.Record, beforeData content.Data, rev *core.Record) (bool, error) {
	if before == nil {
		return false, nil
	}
	revData, err := t.prosemirror(ctx, rev, "")
	if err != nil {
		return false, err
	}
	a, err := t.content.ProsemirrorToPlainText(ctx, beforeData)
	if err != nil {
		return false, err
	}
	b, err := t.content.ProsemirrorToPlainText(ctx, revData)
	if err != nil {
		return false, err
	}
	return editDistanceOver(before.GetString("title")+a, rev.GetString("title")+b, changeThreshold), nil
}

// editDistanceOver reports whether the Levenshtein distance between a and
// b, counted in UTF-16 code units like the ukkonen package, is over limit.
// Only the band of cells within limit of the diagonal is computed.
func editDistanceOver(a, b string, limit int) bool {
	x, y := utf16.Encode([]rune(a)), utf16.Encode([]rune(b))
	for len(x) > 0 && len(y) > 0 && x[0] == y[0] {
		x, y = x[1:], y[1:]
	}
	for len(x) > 0 && len(y) > 0 && x[len(x)-1] == y[len(y)-1] {
		x, y = x[:len(x)-1], y[:len(y)-1]
	}
	if len(x) > len(y) {
		x, y = y, x
	}
	if len(y)-len(x) > limit {
		return true
	}

	// prev and cur are rows of the distances from a prefix of x to each
	// prefix of y. Cells outside the band are over limit.
	over := limit + 1
	prev, cur := make([]int, len(y)+1), make([]int, len(y)+1)
	for j := range prev {
		prev[j] = min(j, over)
	}
	for i := 1; i <= len(x); i++ {
		lo, hi := max(1, i-limit), min(len(y), i+limit)
		cur[lo-1] = over
		if lo == 1 {
			cur[0] = min(i, over)
		}
		best := cur[lo-1]
		for j := lo; j <= hi; j++ {
			d := prev[j-1]
			if x[i-1] != y[j-1] {
				d = 1 + min(d, prev[j], cur[j-1])
			}
			cur[j] = min(d, over)
			best = min(best, cur[j])
		}
		if hi < len(y) {
			cur[hi+1] = over
		}
		if best > limit {
			return true
		}
		prev, cur = cur, prev
	}
	return prev[len(y)] > limit
}

// caughtUp returns the users who need no notification of the document's
// update: those emailed about it within emailWindow, and those who viewed
// it since it was last updated.
func caughtUp(app core.App, d *core.Record) (map[string]bool, error) {
	since := types.NowDateTime().Add(-emailWindow).String()
	var ids []string
	err := app.DB().Select("userId").From(notificationsName).
		Where(dbx.HashExp{"documentId": d.Id}).
		AndWhere(dbx.NewExp("emailedAt != '' AND emailedAt >= {:since}", dbx.Params{"since": since})).
		Union(app.DB().Select("userId").From("views").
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
