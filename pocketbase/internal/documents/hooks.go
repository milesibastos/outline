package documents

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// bindHooks binds the Document model's hooks, so every writer of a
// document gets them: the urlId and version of a new document, the title
// history, collaborators and revision count of each save, the collection's
// documentStructure, the owner events, and the reload of editors when the
// state changes. It also binds the memberships' hooks (see
// bindMembershipHooks). Templates share the documents table but are
// Outline's Template model, which has none of these hooks besides the urlId.
func bindHooks(app core.App, deps service.Deps) {
	app.OnRecordCreate(documentsName).BindFunc(func(e *core.RecordEvent) error {
		d := e.Record
		if d.GetString("urlId") == "" {
			d.Set("urlId", urls.NewURLID())
		}
		if d.GetBool("template") {
			return e.Next()
		}
		if d.GetInt("version") == 0 {
			d.Set("version", documentVersion)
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
		d, orig, ctx := e.Record, e.Record.Original(), e.App.Context()
		if d.GetBool("template") || ctx.Value(withoutHooksKey{}) != nil {
			return e.Next()
		}
		deleted := setDeletedBy(e)
		if err := processUpdate(e, deps.Content); err != nil {
			return err
		}
		if err := checkParentDocument(e.App, d, orig); err != nil {
			return err
		}
		if deleted {
			if err := removePins(e); err != nil {
				return err
			}
		}
		if err := updateStructure(e); err != nil {
			return err
		}
		if err := e.Next(); err != nil {
			return err
		}

		if _, ok := reqctx.ActorFrom(ctx); !ok {
			return nil
		}
		// publishTitleChangeEvent: published to processors, not stored.
		if d.GetString("title") != orig.GetString("title") {
			ctx := reqctx.WithEvent(ctx, reqctx.EventOptions{Name: "title_change", SkipPersist: true})
			if err := events.Record(ctx, e.App, deps.Events, d, "title_change", nil); err != nil {
				return err
			}
		}
		// publishOwnerEvents
		for _, opts := range collections.OwnerEvents(orig.GetStringSlice("ownerIds"), d.GetStringSlice("ownerIds")) {
			if err := events.Record(reqctx.WithEvent(ctx, opts), e.App, deps.Events, d, opts.Name, nil); err != nil {
				return err
			}
		}
		return nil
	})
	app.OnRecordValidate(documentsName).BindFunc(validateText)

	// notifyCollaborationServer: after the commit, editors load state the
	// actor changed. This is not an OnRecordAfterUpdateSuccess hook because
	// PocketBase runs those with the app that began the transaction, whose
	// context has lost the actor when the save was made in a transaction.
	app.OnRecordUpdate(documentsName).BindFunc(func(e *core.RecordEvent) error {
		ctx := e.App.Context()
		_, ok := reqctx.ActorFrom(ctx)
		reload := ok && ctx.Value(withoutHooksKey{}) == nil && e.Record.GetString("state") != e.Record.Original().GetString("state")
		if err := e.Next(); err != nil || !reload {
			return err
		}
		logger, id := e.App.Logger(), e.Record.Id
		events.AfterCommit(e.App, func() {
			if err := deps.Collab.Reload(ctx, id); err != nil {
				logger.Error("Failed to notify collaboration server", "documentId", id, "error", err)
			}
		})
		return nil
	})
	bindMembershipHooks(app)
}

// processUpdate is Document.processUpdate, which runs before every create
// and update: the title is at most maxTitleLength characters, a changed
// title joins previousTitles, the last modifying user becomes a
// collaborator, the revision count goes up, and missing content is built
// from the text.
func processUpdate(e *core.RecordEvent, conv content.Converter) error {
	d, orig := e.Record, e.Record.Original()
	if utf8.RuneCountInString(d.GetString("title")) > maxTitleLength {
		return api.ValidationError("Document title must be %d characters or less", maxTitleLength)
	}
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
		converted, err := conv.MarkdownToProsemirror(e.App.Context(), d.GetString("text"))
		if err != nil {
			return err
		}
		d.Set("content", converted)
	}
	return nil
}

// validateText is the Document model's length validator on text, which
// Sequelize runs on each save that changes it. The text saved is the
// Markdown serialized from the content, which can be longer than the text
// sent (converted embed links, for example), so the request's own check
// does not cover it. Saves without validation skip it, as Node's
// collaborative updates, which do not write text, never meet it. Outline's
// Template model has no such validator.
func validateText(e *core.RecordEvent) error {
	d := e.Record
	text := d.GetString("text")

	// A text has at least as many bytes as characters: shorter ones fit.
	if len(text) > maxTextLength && !d.GetBool("template") && (d.IsNew() || text != d.Original().GetString("text")) &&
		textLength(text) > maxTextLength {
		return api.ValidationError("Document text content must be %d characters or less (text)", maxTextLength)
	}
	return e.Next()
}

// textLength is the length that Sequelize's len validator (validator.js's
// isLength) gives s: its code points, less the variation selectors U+FE0E
// and U+FE0F that follow emoji.
func textLength(s string) int {
	return utf8.RuneCountInString(s) - strings.Count(s, "\ufe0e") - strings.Count(s, "\ufe0f")
}

// checkParentDocument refuses to nest a document inside itself or one of
// its descendants.
func checkParentDocument(app core.App, d, orig *core.Record) error {
	parent := d.GetString("parentDocumentId")
	if parent == "" || parent == orig.GetString("parentDocumentId") {
		return nil
	}
	nested, err := isDescendant(app, d.Id, parent)
	if err != nil {
		return err
	}
	if nested {
		return api.ValidationError("infinite loop detected, cannot nest a document inside itself")
	}
	return nil
}

// setDeletedBy is ParanoidModel's BeforeDestroy and BeforeRestore hooks for
// documents: a soft delete records the actor as deletedById, replacing any
// earlier deleter, and a restore clears it. Outline's Template model has no
// deletedById attribute, so templates are left alone. It reports whether the
// record was just soft-deleted.
func setDeletedBy(e *core.RecordEvent) (deleted bool) {
	now, before := e.Record.GetString("deletedAt") != "", e.Record.Original().GetString("deletedAt") != ""
	switch {
	case now && !before:
		if actor, ok := reqctx.ActorFrom(e.App.Context()); ok {
			e.Record.Set("deletedById", actor.UserID)
		}
	case !now && before:
		e.Record.Set("deletedById", "")
	}
	return now && !before
}

// removePins is Document's BeforeDestroy hook: a soft-deleted document's
// pins are removed.
func removePins(e *core.RecordEvent) error {
	var pins []*core.Record
	if err := e.App.RecordQuery("pins").AndWhere(dbx.HashExp{"documentId": e.Record.Id}).All(&pins); err != nil {
		return err
	}
	app := e.App.WithContext(reqctx.WithEvent(e.App.Context(), reqctx.EventOptions{}))
	for _, pin := range pins {
		if err := app.Delete(pin); err != nil {
			return err
		}
	}
	return nil
}

// inStructure reports whether the document appears in its collection's
// structure: a published document, not a template, not archived or
// deleted, and in a collection.
func inStructure(d *core.Record) bool {
	return d.GetString("publishedAt") != "" && !d.GetBool("template") && d.GetString("archivedAt") == "" &&
		d.GetString("deletedAt") == "" && d.GetString("outlineCollectionId") != ""
}

// editStructure applies edit to the structure of the document's live
// collection, and saves it when edit reports a change.
func editStructure(e *core.RecordEvent, collectionID string, edit func(nodes []Node) ([]Node, bool)) error {
	c, err := records.FindByPk(e.App, "collections", collectionID, false)
	if err != nil || c == nil {
		return err
	}
	nodes, changed := edit(Structure(c))
	if !changed {
		return nil
	}
	return saveStructure(e.App.Context(), e.App, c, nodes)
}

// updateStructure is updateCollectionStructure: a new title, icon or color
// of a document in the structure is written to its node, and a document
// that leaves the structure (archived, deleted or unpublished) is removed
// from it with its subtree. Moves, restores and publishing, which choose
// the position, add documents to the structure themselves.
//
// An archived collection keeps the nodes of its archived documents, so a
// deleted archived document is removed too, as Collection.deleteDocument
// does.
func updateStructure(e *core.RecordEvent) error {
	d, orig := e.Record, e.Record.Original()
	collectionID := orig.GetString("outlineCollectionId")
	deletedArchived := orig.GetString("archivedAt") != "" && orig.GetString("deletedAt") == "" && d.GetString("deletedAt") != ""
	switch {
	case (inStructure(orig) && !inStructure(d)) || (deletedArchived && collectionID != ""):
		return editStructure(e, collectionID, func(nodes []Node) ([]Node, bool) {
			nodes, removed, _ := removeNode(nodes, d.Id)
			return nodes, removed != nil
		})
	case inStructure(d) && (d.GetString("title") != orig.GetString("title") ||
		d.GetString("icon") != orig.GetString("icon") || d.GetString("color") != orig.GetString("color")):
		return editStructure(e, d.GetString("outlineCollectionId"), func(nodes []Node) ([]Node, bool) {
			return nodes, replaceNode(nodes, d)
		})
	}
	return nil
}

type keepStructureKey struct{}

type withoutHooksKey struct{}

// WithoutHooks returns a context whose document updates skip the Document
// model's update hooks, before and after the save (the reload of editors
// too), like Sequelize's hooks: false. Callers set what the hooks would have
// set themselves. Document creations still run their hooks.
func WithoutHooks(ctx context.Context) context.Context {
	return context.WithValue(ctx, withoutHooksKey{}, true)
}

// KeepStructure returns a context whose document creations leave the
// collection's documentStructure as it is, for writers that build it once
// every document exists, as imports do (AppendToStructure).
func KeepStructure(ctx context.Context) context.Context {
	return context.WithValue(ctx, keepStructureKey{}, true)
}

// addToStructure is addDocumentToCollectionStructure: a document created
// published goes first in its collection, or under its parent.
func addToStructure(e *core.RecordEvent) error {
	d := e.Record
	if !inStructure(d) || e.App.Context().Value(keepStructureKey{}) != nil {
		return nil
	}
	return editStructure(e, d.GetString("outlineCollectionId"), func(nodes []Node) ([]Node, bool) {
		if findNode(nodes, d.Id) != nil {
			return nodes, false
		}
		first := 0
		return insertNode(nodes, d.GetString("parentDocumentId"), shallowNode(d, nil), &first), true
	})
}
