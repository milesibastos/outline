package revisions

import (
	"context"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/records"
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
	doc, err := documents.Find(app, props.DocumentID, false)
	if err != nil || doc == nil || records.IsNull(doc, "content") {
		return err
	}
	language, err := p.Deps.Content.DetectLanguage(ctx, content.Data(doc.GetString("content")))
	if err != nil {
		return err
	}

	// Only the derived column, without hooks, so that concurrent
	// collaborative saves are not overwritten and updatedAt keeps its
	// value.
	_, err = app.DB().Update("documents", dbx.Params{"language": language}, dbx.HashExp{"id": doc.Id}).Execute()
	return err
}

// scheduleUpdateText queues DocumentUpdateTextTask for a document.
func (p Processors) scheduleUpdateText(app core.App, documentID string) error {
	return p.Queue.EnqueueWith(app, updateTextTask, UpdateTextProps{DocumentID: documentID}, jobs.Options{})
}

// isNew reports whether the document was created or published in the last
// five minutes.
func isNew(doc *core.Record) bool {
	since := time.Now().Add(-5 * time.Minute)
	return doc.GetDateTime("createdAt").Time().After(since) || doc.GetDateTime("publishedAt").Time().After(since)
}
