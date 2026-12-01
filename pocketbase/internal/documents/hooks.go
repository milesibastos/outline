package documents

import (
	"slices"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// bindHooks binds the Document model's hooks, so every writer of a
// document gets them: the urlId, title history, collaborators and revision
// count of each save, and the collection's documentStructure.
func bindHooks(app core.App, deps service.Deps) {
	app.OnRecordCreate(documentsName).BindFunc(func(e *core.RecordEvent) error {
		d := e.Record
		if d.GetString("urlId") == "" {
			d.Set("urlId", urls.NewURLID())
		}
		if err := processUpdate(e, deps.Content); err != nil {
			return err
		}
		if err := e.Next(); err != nil {
			return err
		}
		return addToStructure(e)
	})
	app.OnRecordUpdate(documentsName).BindFunc(func(e *core.RecordEvent) error {
		d, orig := e.Record, e.Record.Original()
		if err := processUpdate(e, deps.Content); err != nil {
			return err
		}
		if err := checkParentDocument(e.App, d, orig); err != nil {
			return err
		}
		if err := updateStructure(e); err != nil {
			return err
		}
		if err := e.Next(); err != nil {
			return err
		}
		// publishTitleChangeEvent: published to processors, not stored.
		if _, ok := reqctx.ActorFrom(e.Context); ok && d.GetString("title") != orig.GetString("title") {
			ctx := reqctx.WithEvent(e.Context, reqctx.EventOptions{Name: "title_change", SkipPersist: true})
			return events.Record(ctx, e.App, deps.Events, d, "title_change", nil)
		}
		return nil
	})
}

// processUpdate is Document.processUpdate, which runs before every create
// and update: the title is never null, a changed title joins
// previousTitles, the last modifying user becomes a collaborator, the
// revision count goes up, and missing content is built from the text.
func processUpdate(e *core.RecordEvent, conv content.Converter) error {
	d, orig := e.Record, e.Record.Original()
	if previous := orig.GetString("title"); previous != "" && previous != d.GetString("title") {
		titles := d.GetStringSlice("previousTitles")
		if !slices.Contains(titles, previous) {
			d.Set("previousTitles", append(titles, previous))
		}
	}
	collaborators := d.GetStringSlice("collaboratorIds")
	if modifier := d.GetString("lastModifiedById"); modifier != "" && !slices.Contains(collaborators, modifier) {
		collaborators = append(collaborators, modifier)
	}
	if collaborators == nil {
		collaborators = []string{}
	}
	d.Set("collaboratorIds", collaborators)
	d.Set("revisionCount", d.GetInt("revisionCount")+1)
	if records.IsNull(d, "content") {
		if d.GetString("text") == "" {
			d.Set("content", content.EmptyDoc)
			return nil
		}
		converted, err := conv.MarkdownToProsemirror(e.Context, d.GetString("text"))
		if err != nil {
			return err
		}
		d.Set("content", converted)
	}
	return nil
}

// checkParentDocument refuses to nest a document inside itself or one of
// its descendants.
func checkParentDocument(app core.App, d, orig *core.Record) error {
	parent := d.GetString("parentDocumentId")
	if parent == "" || parent == orig.GetString("parentDocumentId") {
		return nil
	}
	if parent == d.Id {
		return api.ValidationError("infinite loop detected, cannot nest a document inside itself")
	}
	children, err := childDocumentIDs(app, d.Id, "", false)
	if err != nil {
		return err
	}
	if slices.Contains(children, parent) {
		return api.ValidationError("infinite loop detected, cannot nest a document inside itself")
	}
	return nil
}

// inStructure reports whether the document appears in its collection's
// structure: published, not archived and in a collection. Templates are
// never published into the structure.
func inStructure(d *core.Record) bool {
	return d.GetString("publishedAt") != "" && d.GetString("archivedAt") == "" && d.GetString("outlineCollectionId") != ""
}

// liveCollection returns the document's collection unless it is deleted.
func liveCollection(app core.App, d *core.Record) (*core.Record, error) {
	return records.FindByPk(app, "collections", d.GetString("outlineCollectionId"), false)
}

// updateStructure is updateCollectionStructure: a new title, icon or color
// of a document in the structure is written to its node.
func updateStructure(e *core.RecordEvent) error {
	d, orig := e.Record, e.Record.Original()
	if !inStructure(d) || (d.GetString("title") == orig.GetString("title") &&
		d.GetString("icon") == orig.GetString("icon") && d.GetString("color") == orig.GetString("color")) {
		return nil
	}
	c, err := liveCollection(e.App, d)
	if err != nil || c == nil {
		return err
	}
	return saveStructure(e.Context, e.App, c, replaceNode(structureOf(c), d))
}

// addToStructure is addDocumentToCollectionStructure: a document created
// published goes first in its collection, or under its parent.
func addToStructure(e *core.RecordEvent) error {
	d := e.Record
	if !inStructure(d) {
		return nil
	}
	c, err := liveCollection(e.App, d)
	if err != nil || c == nil {
		return err
	}
	nodes := structureOf(c)
	if containsNode(nodes, d.Id) {
		return nil
	}
	first := 0
	return saveStructure(e.Context, e.App, c, insertNode(nodes, d.GetString("parentDocumentId"), shallowNode(d, nil), &first))
}
