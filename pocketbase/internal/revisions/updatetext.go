package revisions

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
)

// This file ports DocumentUpdateTextTask. The collaboration store and the
// documents.* endpoints already save the Markdown text with the content,
// so the task only detects the document's language.

// updateTextTask is the name of DocumentUpdateTextTask.
const updateTextTask = "DocumentUpdateTextTask"

// UpdateTextProps is the payload of DocumentUpdateTextTask. Outline passes
// the whole event, of which the task reads the document.
type UpdateTextProps struct {
	DocumentID string `json:"documentId"`
}

// UpdateText is DocumentUpdateTextTask: it stores the language the sidecar
// detects in the document's content.
func (p Processors) UpdateText(ctx context.Context, app core.App, props UpdateTextProps) error {
	var doc struct {
		Content  string `db:"content"`
		Language string `db:"language"`
	}
	err := app.DB().Select("COALESCE(content, '') AS content", "language").From("documents").
		Where(dbx.HashExp{"id": props.DocumentID, "deletedAt": ""}).One(&doc)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (doc.Content == "" || doc.Content == "null") {
		return nil
	}
	if err != nil {
		return err
	}
	language, err := p.Deps.Content.DetectLanguage(ctx, content.Data(doc.Content))
	if err != nil || language == doc.Language {
		return err
	}

	// Only the derived column, without hooks, so that concurrent
	// collaborative saves are not overwritten and updatedAt keeps its
	// value.
	_, err = app.DB().Update("documents", dbx.Params{"language": language}, dbx.HashExp{"id": props.DocumentID}).Execute()
	return err
}

// scheduleUpdateText queues DocumentUpdateTextTask for a document, once:
// the task reads the content when it runs.
func (p Processors) scheduleUpdateText(app core.App, documentID string) error {
	return p.Queue.EnqueueWith(app, updateTextTask, UpdateTextProps{DocumentID: documentID},
		jobs.Options{Key: "document-update-text:" + documentID})
}

// isNew reports whether the document was created or published in the last
// five minutes.
func isNew(app core.App, documentID string) (bool, error) {
	var doc struct {
		CreatedAt   types.DateTime `db:"createdAt"`
		PublishedAt types.DateTime `db:"publishedAt"`
	}
	err := app.DB().Select("createdAt", "publishedAt").From("documents").
		Where(dbx.HashExp{"id": documentID}).One(&doc)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	since := time.Now().Add(-5 * time.Minute)
	return doc.CreatedAt.Time().After(since) || doc.PublishedAt.Time().After(since), err
}
