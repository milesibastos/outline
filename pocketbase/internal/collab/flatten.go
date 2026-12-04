package collab

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// This file ports server/commands/documentStateFlattener.ts,
// DocumentStateProcessor and FlattenDocumentStateTask.

// FlattenProps is the payload of FlattenDocumentStateTask. Outline also
// passes the actor that notifies the collaboration server, which the
// sidecar's reload does not need.
type FlattenProps struct {
	DocumentID string `json:"documentId"`
}

// RegisterTasks registers DocumentStateProcessor and
// FlattenDocumentStateTask on the queue, and schedules the task when the
// last collaboration connection to a document closes.
func RegisterTasks(app core.App, q *jobs.Queue, deps service.Deps) {
	f := flattener{deps: deps}
	task := jobs.Define(q, flattenDocumentStateTask, jobs.TaskOptions{}, func(ctx context.Context, app core.App, props FlattenProps) error {
		_, err := f.flatten(ctx, app, props.DocumentID, time.Now())
		return err
	})
	f.schedule = task.ScheduleWith
	q.Processor(documentStateProcessor, []string{"documents.update.debounced"}, f.process)
	sessionsOf(app).onClosed(f.closed)
}

const (
	// flattenStateLength is the state length, in bytes, above which state
	// is replaced with state that has no edit history.
	flattenStateLength = 250_000

	// flattenMinFractionSaved is the minimum fraction of the length that the
	// new state must save.
	flattenMinFractionSaved = 0.2

	// flattenMinBytesSaved is the minimum number of bytes that the new state
	// must save.
	flattenMinBytesSaved = 1_000
)

// Job names, as the Node classes.
const (
	documentStateProcessor   = "DocumentStateProcessor"
	flattenDocumentStateTask = "FlattenDocumentStateTask"
)

// flattener flattens collaborative state, and schedules
// FlattenDocumentStateTask with schedule.
type flattener struct {
	deps     service.Deps
	schedule func(app core.App, props FlattenProps, opts jobs.Options) error
}

// process is DocumentStateProcessor: it flattens the state of a document
// once nobody has edited it for some time, so that users are unlikely to
// see the reset.
func (f flattener) process(ctx context.Context, app core.App, ev events.Event) error {
	_, err := f.flatten(ctx, app, ev.DocumentID, ev.CreatedAt)
	return err
}

// closed schedules FlattenDocumentStateTask after the last collaboration
// connection to a document closed, as PersistenceExtension.onDisconnect.
// Outline does so for rooms that changed, which the sidecar does not
// report, so it does so for state large enough to flatten. One job is queued per
// document, and it checks the conditions when it runs.
func (f flattener) closed(app core.App, documentID string) {
	var length int
	err := app.DB().Select("COALESCE(octet_length(state), 0)").From("documents").
		Where(dbx.HashExp{"id": documentID}).Row(&length)
	if err == nil && largeState(length) {
		err = f.schedule(app, FlattenProps{DocumentID: documentID}, jobs.Options{
			Delay: time.Minute,
			Key:   "flatten-document-state:" + documentID,
		})
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		app.Logger().Error("Unable to schedule FlattenDocumentStateTask", "documentId", documentID, "error", err)
	}
}

// flatten is documentStateFlattener: it replaces the collaborative state of
// an idle document with new state that has no edit history, when the state
// is large and mostly history. Nothing changes while a collaboration session
// is open or when the document was updated after since. The state
// generation increments, so that editors of the earlier generation connect
// again. It reports whether the state was replaced.
func (f flattener) flatten(ctx context.Context, app core.App, documentID string, since time.Time) (bool, error) {
	// Read the length first, most documents are far below the threshold.
	var doc struct {
		Length     int            `db:"length"`
		Generation int            `db:"stateGeneration"`
		UpdatedAt  types.DateTime `db:"updatedAt"`
	}
	err := app.DB().Select("COALESCE(octet_length(state), 0) AS length", "stateGeneration", "updatedAt").
		From("documents").Where(dbx.HashExp{"id": documentID}).One(&doc)

	// A change after the given time means that the document is not idle, and
	// users with the document open would see their editor reset.
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!largeState(doc.Length) ||
		doc.UpdatedAt.Time().After(since) || SessionExists(app, documentID)) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	// The state read belongs to the document checked above.
	unchanged := dbx.HashExp{"id": documentID, "stateGeneration": doc.Generation, "updatedAt": doc.UpdatedAt}
	var old string
	err = app.DB().Select("state").From("documents").Where(unchanged).Row(&old)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	// The conversion runs outside any transaction, which would hold the only
	// write connection while the sidecar works.
	data, err := f.deps.Content.StateToProsemirror(ctx, old)
	if err != nil {
		return false, err
	}
	state, err := f.deps.Content.ProsemirrorToState(ctx, data)
	if err != nil {
		return false, err
	}
	oldLen, newLen := stateBytes(old), stateBytes(state)
	minSaved := max(float64(oldLen)*flattenMinFractionSaved, flattenMinBytesSaved)
	if float64(newLen)+minSaved >= float64(oldLen) || SessionExists(app, documentID) {
		return false, nil
	}

	// Silent writes, such as anchoring a comment, change the state but keep
	// updatedAt and stateGeneration, so the row must also still have the
	// state read here.
	unchanged["state"] = old

	// Like document.update with silent and hooks off: updatedAt stays and no
	// record hooks or events run.
	res, err := app.DB().Update("documents",
		dbx.Params{"state": state, "stateGeneration": doc.Generation + 1}, unchanged).Execute()
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	app.Logger().Info("Flattened collaborative state",
		"documentId", documentID, "from", oldLen, "to", newLen)

	// Editors of the earlier generation reconnect when they next save if this
	// fails, so the error is not fatal.
	if err := f.deps.Collab.Reload(ctx, documentID); err != nil {
		app.Logger().Error("Unable to notify collaboration server",
			"documentId", documentID, "error", err)
	}
	return true, nil
}

// largeState reports whether base64 state of the length is, decoded, above
// flattenStateLength.
func largeState(length int) bool { return length*3/4 > flattenStateLength }

// stateBytes is the length of base64 state once decoded.
func stateBytes(state string) int {
	return base64.StdEncoding.DecodedLen(len(state)) - (len(state) - len(strings.TrimRight(state, "=")))
}
