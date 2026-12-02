package collab

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// This file ports server/commands/documentStateFlattener.ts,
// DocumentStateProcessor and FlattenDocumentStateTask.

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

// FlattenProps is the payload of FlattenDocumentStateTask. Outline also
// passes the actor that notifies the collaboration server, which the
// sidecar's reload does not need.
type FlattenProps struct {
	DocumentID string `json:"documentId"`
}

// RegisterTasks registers DocumentStateProcessor and
// FlattenDocumentStateTask on the queue.
func RegisterTasks(q *jobs.Queue, deps service.Deps) {
	f := flattener{deps: deps, queue: q}
	jobs.Define(q, flattenDocumentStateTask, jobs.TaskOptions{}, func(ctx context.Context, app core.App, props FlattenProps) error {
		_, err := f.flatten(ctx, app, props.DocumentID, time.Now())
		return err
	})
	q.Processor(documentStateProcessor, []string{"documents.update", "documents.update.debounced"}, f.process)
}

// flattener flattens collaborative state, and queues FlattenDocumentStateTask
// on queue.
type flattener struct {
	deps  service.Deps
	queue interface {
		EnqueueWith(app core.App, name string, props any, opts jobs.Options) error
	}
}

// process is DocumentStateProcessor: it flattens the state of a document
// once nobody has edited it for some time (documents.update.debounced), so
// that users are unlikely to see the reset.
//
// It also schedules FlattenDocumentStateTask when the last connection to a
// changed room leaves, which Outline does in
// PersistenceExtension.onDisconnect: the sidecar reports that as a
// collaborative save with done set. One job is queued per document, and it
// checks the conditions when it runs.
func (f flattener) process(ctx context.Context, app core.App, ev events.Event) error {
	switch ev.Name {
	case "documents.update.debounced":
		_, err := f.flatten(ctx, app, ev.DocumentID, ev.CreatedAt)
		return err
	case "documents.update":
		if ev.Data["multiplayer"] != true || ev.Data["done"] != true {
			return nil
		}
		return f.queue.EnqueueWith(app, flattenDocumentStateTask, FlattenProps{DocumentID: ev.DocumentID}, jobs.Options{
			Delay: time.Minute,
			Key:   "flatten-document-state:" + ev.DocumentID,
		})
	}
	return nil
}

// flatten is documentStateFlattener: it replaces the collaborative state of
// an idle document with new state that has no edit history, when the state
// is large and mostly history. Nothing changes while a collaboration session
// is open or when the document was updated after since. The state
// generation increments, so that editors of the earlier generation connect
// again. It reports whether the state was replaced.
func (f flattener) flatten(ctx context.Context, app core.App, documentID string, since time.Time) (bool, error) {
	// Read only the length first, most documents are far below the threshold.
	var length int
	err := app.DB().Select("COALESCE(length(state), 0)").From("documents").
		Where(dbx.HashExp{"id": documentID}).Row(&length)
	if errors.Is(err, sql.ErrNoRows) || err == nil && length*3/4 <= flattenStateLength {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	var doc struct {
		State      string         `db:"state"`
		Generation int            `db:"stateGeneration"`
		UpdatedAt  types.DateTime `db:"updatedAt"`
	}
	err = app.DB().Select("state", "stateGeneration", "updatedAt").From("documents").
		Where(dbx.HashExp{"id": documentID}).One(&doc)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// A change after the given time means that the document is not idle, and
	// users with the document open would see their editor reset.
	if !idle(app, documentID, doc.UpdatedAt, since) {
		return false, nil
	}
	oldLen := stateBytes(doc.State)
	if oldLen <= flattenStateLength {
		return false, nil
	}

	// The conversion runs outside the transaction, which would hold the only
	// write connection while the sidecar works; the update below applies
	// only if the state is still the one converted.
	data, err := f.deps.Content.StateToProsemirror(ctx, doc.State)
	if err != nil {
		return false, err
	}
	state, err := f.deps.Content.ProsemirrorToState(ctx, data)
	if err != nil {
		return false, err
	}
	newLen := stateBytes(state)
	minSaved := max(float64(oldLen)*flattenMinFractionSaved, flattenMinBytesSaved)
	if float64(newLen)+minSaved >= float64(oldLen) {
		return false, nil
	}

	flattened := false
	err = app.RunInTransaction(func(tx core.App) error {
		var updatedAt types.DateTime
		err := tx.DB().Select("updatedAt").From("documents").
			Where(dbx.HashExp{"id": documentID, "state": doc.State}).Row(&updatedAt)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !idle(tx, documentID, updatedAt, since) {
			return nil
		}
		if err != nil {
			return err
		}
		// Like document.update with silent and hooks off: updatedAt stays and
		// no record hooks or events run.
		if _, err := tx.DB().Update("documents",
			dbx.Params{"state": state, "stateGeneration": doc.Generation + 1},
			dbx.HashExp{"id": documentID},
		).Execute(); err != nil {
			return err
		}
		flattened = true
		return nil
	})
	if err != nil || !flattened {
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

// idle reports whether the document was not updated after since and has no
// collaboration session open.
func idle(app core.App, documentID string, updatedAt types.DateTime, since time.Time) bool {
	return !updatedAt.Time().After(since) && !SessionExists(app, documentID)
}

// stateBytes is the length of base64 state once decoded.
func stateBytes(state string) int {
	return base64.StdEncoding.DecodedLen(len(state)) - (len(state) - len(strings.TrimRight(state, "=")))
}
