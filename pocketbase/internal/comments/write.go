package comments

import (
	"errors"
	"slices"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// commentInput reads the data and text of comments.create and update. data
// is nil when it was not sent; a null is sent on for the sidecar to refuse,
// as the request schema does.
func commentInput(b api.Body) (content.Data, string, error) {
	text, err := b.String("text")
	if err != nil {
		return nil, "", err
	}
	var data content.Data
	if b.Has("data") {
		data = content.Data(b["data"])
	} else if text == "" {
		return nil, "", api.ValidationError("One of data or text is required")
	}
	return data, text, nil
}

// prepare turns the request's text or data into the comment's data. The
// images of the text are copied to attachments of the actor, after the
// comment is authorized and before any lock, as this can be slow, unless
// the text is taken as sent (documents.WithTextAsSent). The input is
// validated first, as the route's schema does before the copy, and
// prepared again only when images were copied. discard deletes the copies,
// for a comment that is not saved.
func (h *handlers) prepare(r *service.Request, data content.Data, text string) (out content.Data, discard func(), err error) {
	discard = func() {}
	if out, err = h.conv.PrepareComment(r.Ctx, data, text); err != nil {
		return nil, discard, sidecarError(err)
	}
	if documents.TextAsSent(r.E.Request.Context()) {
		return out, discard, nil
	}
	copied, discard, err := h.deps.ReplaceMarkdownImages(r, text, false)
	if err != nil || copied == text {
		return out, discard, err
	}
	if out, err = h.conv.PrepareComment(r.Ctx, data, copied); err != nil {
		return nil, discard, sidecarError(err)
	}
	return out, discard, nil
}

func (h *handlers) create(r *service.Request, b api.Body) error {
	documentID, err := b.UUID("documentId")
	if err != nil {
		return err
	}
	id, err := b.OptionalUUID("id")
	if err != nil {
		return err
	}
	parentID, err := b.OptionalUUID("parentCommentId")
	if err != nil {
		return err
	}
	data, text, err := commentInput(b)
	if err != nil {
		return err
	}
	anchor, err := readAnchor(b)
	if err != nil {
		return err
	}
	if (anchor.AnchorPrefix != "" || anchor.AnchorSuffix != "") && anchor.AnchorText == "" {
		return api.ValidationError("anchorPrefix and anchorSuffix require anchorText")
	}
	if anchor.AnchorText != "" && anchor.AnchorNodeID != "" {
		return api.ValidationError("anchorText and anchorNodeId are mutually exclusive")
	}

	d, err := loadDocument(r, r.E.App, documentID, "comment")
	if err != nil {
		return err
	}
	data, discard, err := h.prepare(r, data, text)
	saved := false
	defer func() {
		if !saved {
			discard()
		}
	}()
	if err != nil {
		return err
	}
	if id == "" {
		id = uuid.NewString()
	}
	anchor.CommentID, anchor.UserID = id, r.Actor.ID()
	anchored := anchor.AnchorText != "" || anchor.AnchorNodeID != ""

	// Copying the images of the text can be slow: the mark is added to the
	// document as it is now, not as it was read to authorize the comment.
	if anchored {
		if d, err = loadDocument(r, r.E.App, documentID, "comment"); err != nil {
			return err
		}
	}

	var comment *core.Record
	for attempt := 0; ; attempt++ {
		var marked *content.Anchored
		if anchored {
			if marked, err = h.anchor(r, d.Record, anchor); err != nil {
				return err
			}
		}
		err = r.E.App.RunInTransaction(func(tx core.App) error {
			// The document was authorized before the slow sidecar calls:
			// authorize it again, as Outline does under its row lock.
			if _, err := loadDocument(r, tx, documentID, "comment"); err != nil {
				return err
			}
			if marked != nil {
				if err := saveAnchored(r, tx, d.Record, marked); err != nil {
					return err
				}
			}
			c, err := newComment(r, tx, id, documentID, parentID, data)
			comment = c
			return err
		})
		if !errors.Is(err, errDocumentChanged) || attempt == maxAnchorAttempts-1 {
			break
		}

		// Another write changed the document while the mark was added: add
		// it again to what is stored now.
		if d, err = loadDocument(r, r.E.App, documentID, "comment"); err != nil {
			return err
		}
	}
	if errors.Is(err, errDocumentChanged) {
		return api.DocumentConflictError("Document was modified while the comment was anchored")
	}
	if err != nil {
		return err
	}
	saved = true
	return respond(r, []*core.Record{comment}, nil, nil)
}

// newComment saves a new comment as the actor (Comment.createWithCtx).
func newComment(r *service.Request, tx core.App, id, documentID, parentID string, data content.Data) (*core.Record, error) {
	c, err := records.NewIn(tx, commentsName)
	if err != nil {
		return nil, err
	}
	c.Id = id
	c.Set("data", data)
	c.Set("createdById", r.Actor.ID())
	c.Set("documentId", documentID)
	c.Set("parentCommentId", parentID)
	return c, tx.WithContext(r.Audited(reqctx.EventOptions{})).Save(c)
}

// readAnchor reads where comments.create anchors an inline comment.
func readAnchor(b api.Body) (a content.CommentAnchor, err error) {
	for _, f := range []struct {
		key string
		dst *string
	}{
		{"anchorText", &a.AnchorText}, {"anchorPrefix", &a.AnchorPrefix},
		{"anchorSuffix", &a.AnchorSuffix}, {"anchorNodeId", &a.AnchorNodeID},
	} {
		if *f.dst, err = b.String(f.key); err != nil {
			return a, err
		}
	}
	return a, nil
}

// maxAnchorAttempts bounds how often a new comment's mark is added again
// when the document keeps changing underneath it.
const maxAnchorAttempts = 3

// errDocumentChanged is a document written between reading it and saving
// it with a new comment mark.
var errDocumentChanged = errors.New("comments: the document changed while anchoring")

// anchor asks the sidecar to add the new comment's mark to the document.
// It runs outside the transaction, so the slow conversion does not hold the
// database's only write slot; saveAnchored then checks nothing changed.
func (h *handlers) anchor(r *service.Request, d *core.Record, a content.CommentAnchor) (*content.Anchored, error) {
	a.DocumentSource = source(d, true)
	anchored, err := h.conv.AnchorComment(r.Ctx, a)
	if err != nil {
		return nil, sidecarError(err)
	}
	if anchored == nil {
		return nil, api.ValidationError("Could not anchor comment to the provided location in the document")
	}
	return anchored, nil
}

// saveAnchored saves the document with the comment mark, unless it changed
// since it was read: Outline holds a row lock on it instead. The save runs
// the document's hooks, which reload open editors, but is silent so adding
// a comment does not mark the document as updated.
func saveAnchored(r *service.Request, tx core.App, read *core.Record, a *content.Anchored) error {
	d, err := tx.FindRecordById("documents", read.Id)
	if err != nil {
		return err
	}
	if d.GetString("state") != read.GetString("state") || d.GetString("content") != read.GetString("content") {
		return errDocumentChanged
	}
	d.Set("state", a.State)
	d.Set("content", a.Content)
	return records.SaveSilent(tx, r.Ctx, d)
}

func (h *handlers) update(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	data, text, err := commentInput(b)
	if err != nil {
		return err
	}
	c, err := findComment(r.E.App, id)
	if err != nil {
		return err
	}
	if _, err := authorizeComment(r, r.E.App, c, "update", "comment"); err != nil {
		return err
	}
	data, discard, err := h.prepare(r, data, text)
	saved := false
	defer func() {
		if !saved {
			discard()
		}
	}()
	if err != nil {
		return err
	}

	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if c, err = findComment(tx, id); err != nil {
			return err
		}

		// Authorized again: the check above ran before the sidecar call.
		if _, err := authorizeComment(r, tx, c, "update", "comment"); err != nil {
			return err
		}
		before := content.Data(c.GetString("data"))
		c.Set("data", data)
		if !records.Changed(c) {
			return nil
		}
		ctx := r.Audited(reqctx.EventOptions{Data: map[string]any{"newMentionIds": newMentionIDs(before, data)}})
		return tx.WithContext(ctx).Save(c)
	})
	if err != nil {
		return err
	}
	saved = true
	return respond(r, []*core.Record{c}, nil, nil)
}

// newMentionIDs are the user and group mentions in after that were not in
// before, which the notifications for an edited comment go to.
func newMentionIDs(before, after content.Data) []string {
	out := []string{}
	for _, kind := range []string{"user", "group"} {
		existing := content.Mentions(before, kind)
		for _, id := range content.Mentions(after, kind) {
			if !slices.Contains(existing, id) {
				out = append(out, id)
			}
		}
	}
	return out
}

func (h *handlers) delete(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := findComment(tx, id)
		if err != nil {
			return err
		}
		if _, err := authorizeComment(r, tx, c, "delete", "comment"); err != nil {
			return err
		}

		// destroyWithCtx on a paranoid model: deletedAt is set and the event
		// is comments.delete, without a changeset.
		c.Set("deletedAt", types.NowDateTime())
		if err := tx.WithContext(reqctx.WithoutEvent(r.Ctx)).Save(c); err != nil {
			return err
		}
		return events.Record(r.Audited(reqctx.EventOptions{}), tx, h.deps.Events, c, "delete", nil)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

func (h *handlers) resolve(r *service.Request, b api.Body) error {
	return h.setResolved(r, b, "resolve", func(c *core.Record) error {
		if !c.GetDateTime("resolvedAt").IsZero() {
			return api.ValidationError("Comment is already resolved")
		}
		if c.GetString("parentCommentId") != "" {
			return api.ValidationError("Cannot resolve a reply")
		}
		c.Set("resolvedById", r.Actor.ID())
		c.Set("resolvedAt", types.NowDateTime())
		return nil
	})
}

func (h *handlers) unresolve(r *service.Request, b api.Body) error {
	return h.setResolved(r, b, "unresolve", func(c *core.Record) error {
		if c.GetDateTime("resolvedAt").IsZero() {
			return api.ValidationError("Comment is not resolved")
		}
		c.Set("resolvedById", "")
		c.Set("resolvedAt", "")
		return nil
	})
}

// setResolved is comments.resolve and unresolve: the change is saved
// silently, and the hooks give the thread's replies the same state.
func (h *handlers) setResolved(r *service.Request, b api.Body, action string, change func(*core.Record) error) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	var c *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if c, err = findComment(tx, id); err != nil {
			return err
		}
		if _, err := authorizeComment(r, tx, c, action, "update"); err != nil {
			return err
		}
		if err := change(c); err != nil {
			return err
		}
		return records.SaveSilent(tx, r.Audited(reqctx.EventOptions{}), c)
	})
	if err != nil {
		return err
	}
	return respond(r, []*core.Record{c}, nil, nil)
}
