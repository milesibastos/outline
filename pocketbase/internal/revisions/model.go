// Package revisions ports Outline's document revisions: the Revision model
// queries (server/models/Revision.ts) and the revisions.* endpoints
// (server/routes/api/revisions).
package revisions

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Collection is the name of the revisions collection.
const Collection = "revisions"

// LatestID is RevisionHelper.latestId: the stable id under which the
// current state of a document is presented as a revision.
func LatestID(documentID string) string { return "latest-" + documentID }

// FindByID is Revision.findByPk: a revision that is not deleted, or nil.
// Revisions have no urlId, so an id that is not a uuid finds nothing.
func FindByID(app core.App, id string) (*core.Record, error) {
	uuid, ok := urls.CanonicalUUID(id)
	if !ok {
		return nil, nil
	}
	return findLatest(app, dbx.HashExp{"id": uuid})
}

// FindLatest is Revision.findLatest: the newest revision of a document, or
// nil when it has none.
func FindLatest(app core.App, documentID string) (*core.Record, error) {
	return findLatest(app, dbx.HashExp{"documentId": documentID})
}

// FindByIDForDocument is Revision.findByIdForDocument: the revision with
// that id if it belongs to the document, or nil. An id that is not a uuid
// finds nothing.
func FindByIDForDocument(app core.App, id, documentID string) (*core.Record, error) {
	uuid, ok := urls.CanonicalUUID(id)
	if !ok {
		return nil, nil
	}
	return findLatest(app, dbx.HashExp{"id": uuid, "documentId": documentID})
}

// FindLatestByUser is Revision.findLatestByUser: the newest revision of the
// document that the user authored or collaborated on, or nil.
func FindLatestByUser(app core.App, documentID, userID string) (*core.Record, error) {
	return findLatest(app, dbx.HashExp{"documentId": documentID}, dbx.Or(
		dbx.HashExp{"userId": userID},
		dbx.NewExp("EXISTS (SELECT 1 FROM json_each([[collaboratorIds]]) WHERE value = {:user})", dbx.Params{"user": userID}),
	))
}

// FindAt is Revision.findAt: the revision that shows the document as it was
// at the time, the newest created at or before it, or nil.
func FindAt(app core.App, documentID string, at time.Time) (*core.Record, error) {
	dt, _ := types.ParseDateTime(at)
	return findLatest(app, dbx.HashExp{"documentId": documentID},
		dbx.NewExp("[[createdAt]] <= {:at}", dbx.Params{"at": dt.String()}))
}

// InRange returns the newest revisions of a document created after
// (unless it is zero) and at or before until, at most limit of them and
// without their content, and how many there are in all.
func InRange(app core.App, documentID string, after, until types.DateTime, limit int) ([]*core.Record, int, error) {
	where := []dbx.Expression{
		dbx.HashExp{"documentId": documentID, "deletedAt": ""},
		dbx.NewExp("[[createdAt]] <= {:until}", dbx.Params{"until": until.String()}),
	}
	if !after.IsZero() {
		where = append(where, dbx.NewExp("[[createdAt]] > {:after}", dbx.Params{"after": after.String()}))
	}
	var revs []*core.Record
	err := app.RecordQuery(Collection).Select(listColumns...).AndWhere(dbx.And(where...)).
		OrderBy("createdAt DESC").Limit(int64(limit)).All(&revs)
	if err != nil || len(revs) < limit {
		return revs, len(revs), err
	}
	count, err := app.CountRecords(Collection, where...)
	return revs, int(count), err
}

// Before is revision.before(): the revision of the same document before
// this one, or nil when it is the first.
func Before(app core.App, rev *core.Record) (*core.Record, error) {
	return findLatest(app, dbx.HashExp{"documentId": rev.GetString("documentId")},
		dbx.NewExp("[[createdAt]] < {:at}", dbx.Params{"at": rev.GetDateTime("createdAt").String()}))
}

// BuildFromDocument is Revision.buildFromDocument: an unsaved revision with
// the document's title, icon, color and content, authored by its last
// editor. It is dated when the document was last touched, as revisions are
// created some time after the edit.
func BuildFromDocument(app core.App, doc *core.Record) (*core.Record, error) {
	rev, err := records.NewIn(app, Collection)
	if err != nil {
		return nil, err
	}
	for _, field := range []string{"title", "icon", "color", "content", "editorVersion", "version"} {
		rev.Set(field, doc.Get(field))
	}
	rev.Set("userId", doc.GetString("lastModifiedById"))
	rev.Set("documentId", doc.Id)
	rev.SetRaw("createdAt", doc.GetDateTime("updatedAt"))
	return rev, nil
}

// CreateFromDocument is Revision.createFromDocument: it saves a revision of
// the document with app, which should be a transaction, recording how the
// actor on ctx authenticated, and writes its revisions.create event.
// collaboratorIDs, when not nil, are the users who edited since the last
// revision.
func CreateFromDocument(ctx context.Context, app core.App, pub events.Publisher, doc *core.Record, collaboratorIDs []string) (*core.Record, error) {
	rev, err := BuildFromDocument(app, doc)
	if err != nil {
		return nil, err
	}
	if actor, _ := reqctx.ActorFrom(ctx); actor.AuthType != "" {
		rev.Set("sourceMetadata", map[string]any{"authType": actor.AuthType})
	}
	if collaboratorIDs != nil {
		rev.Set("collaboratorIds", collaboratorIDs)
	}
	if err := app.WithContext(reqctx.WithoutEvent(ctx)).Save(rev); err != nil {
		return nil, err
	}

	// Every column of a revision but its document and author is left out of
	// Outline's changesets.
	changes := &events.Changes{
		Attributes: map[string]any{"documentId": doc.Id, "userId": rev.GetString("userId")},
		Previous:   map[string]any{},
	}
	ctx = reqctx.WithEvent(ctx, reqctx.EventOptions{Name: "create"})
	return rev, events.Record(ctx, app, pub, rev, "create", changes)
}

// Delete soft deletes a revision with app, which should be a transaction,
// and writes the revision event of ctx's options. Its title and content are
// cleared, as the Revision model's BeforeDestroy hook does, so only its place
// in the history remains.
func Delete(ctx context.Context, app core.App, pub events.Publisher, rev *core.Record) error {
	rev.Set("deletedAt", types.NowDateTime())
	rev.Set("content", nil)
	rev.Set("text", "")
	rev.Set("title", "")
	if err := app.WithContext(reqctx.WithoutEvent(ctx)).Save(rev); err != nil {
		return err
	}
	return events.Record(ctx, app, pub, rev, "delete", nil)
}

// findLatest returns the newest revision that is not deleted and matches
// every condition, or nil.
func findLatest(app core.App, where ...dbx.Expression) (*core.Record, error) {
	rec := &core.Record{}
	err := app.RecordQuery(Collection).
		Where(dbx.And(append(where, dbx.HashExp{"deletedAt": ""})...)).
		OrderBy("createdAt DESC").
		Limit(1).
		One(rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return rec, nil
}
