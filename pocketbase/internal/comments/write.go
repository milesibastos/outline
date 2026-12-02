package comments

import (
	"slices"

	"github.com/google/uuid"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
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

// prepare turns the request's text or data into the comment's data.
func (h *handlers) prepare(r *service.Request, data content.Data, text string) (content.Data, error) {
	out, err := h.conv.PrepareComment(r.Ctx, data, text)
	return out, sidecarError(err)
}

// keepUpdatedAt writes updatedAt back after a save that Outline makes
// silently: PocketBase's autodate field has no such switch.
func keepUpdatedAt(tx core.App, rec *core.Record, updatedAt types.DateTime) error {
	_, err := tx.NonconcurrentDB().Update(rec.Collection().Name,
		dbx.Params{"updatedAt": updatedAt.String()}, dbx.HashExp{"id": rec.Id}).Execute()
	rec.SetRaw("updatedAt", updatedAt)
	return err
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
	var anchor content.CommentAnchor
	for key, dst := range map[string]*string{
		"anchorText": &anchor.AnchorText, "anchorPrefix": &anchor.AnchorPrefix,
		"anchorSuffix": &anchor.AnchorSuffix, "anchorNodeId": &anchor.AnchorNodeID,
	} {
		if *dst, err = b.String(key); err != nil {
			return err
		}
	}
	if (anchor.AnchorPrefix != "" || anchor.AnchorSuffix != "") && anchor.AnchorText == "" {
		return api.ValidationError("anchorPrefix and anchorSuffix require anchorText")
	}
	if anchor.AnchorText != "" && anchor.AnchorNodeID != "" {
		return api.ValidationError("anchorText and anchorNodeId are mutually exclusive")
	}

	if _, err := loadDocument(r, r.E.App, documentID, "comment"); err != nil {
		return err
	}
	if data, err = h.prepare(r, data, text); err != nil {
		return err
	}
	if id == "" {
		id = uuid.NewString()
	}

	var comment *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if anchor.AnchorText != "" || anchor.AnchorNodeID != "" {
			anchor.CommentID, anchor.UserID = id, r.Actor.ID()
			if err := h.anchor(r, tx, documentID, anchor); err != nil {
				return err
			}
		}
		c, err := records.NewIn(tx, commentsName)
		if err != nil {
			return err
		}
		c.Id = id
		c.Set("data", data)
		c.Set("createdById", r.Actor.ID())
		c.Set("documentId", documentID)
		c.Set("parentCommentId", parentID)
		comment = c
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), c)
	})
	if err != nil {
		return err
	}
	return respond(r, []*core.Record{comment}, nil, nil)
}

// anchor adds the new comment's mark to the document, read again in the
// transaction so a concurrent inline comment cannot be overwritten. The
// save runs the document's hooks, which reload open editors, but is silent
// so adding a comment does not mark the document as updated.
func (h *handlers) anchor(r *service.Request, tx core.App, documentID string, a content.CommentAnchor) error {
	d, err := loadDocument(r, tx, documentID, "comment")
	if err != nil {
		return err
	}
	a.DocumentSource = source(d.Record)
	anchored, err := h.conv.AnchorComment(r.Ctx, a)
	if err != nil {
		return sidecarError(err)
	}
	if anchored == nil {
		return api.ValidationError("Could not anchor comment to the provided location in the document")
	}
	updatedAt := d.GetDateTime("updatedAt")
	d.Set("state", anchored.State)
	d.Set("content", anchored.Content)
	if err := tx.SaveWithContext(r.Ctx, d.Record); err != nil {
		return err
	}
	return keepUpdatedAt(tx, d.Record, updatedAt)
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
	if _, _, err := authorizeComment(r, r.E.App, c, "update", "comment"); err != nil {
		return err
	}
	if data, err = h.prepare(r, data, text); err != nil {
		return err
	}

	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if c, err = findComment(tx, id); err != nil {
			return err
		}
		before := content.Data(c.GetString("data"))
		c.Set("data", data)
		if !records.Changed(c) {
			return nil
		}
		ctx := r.Audited(reqctx.EventOptions{Data: map[string]any{"newMentionIds": newMentionIDs(before, data)}})
		return tx.SaveWithContext(ctx, c)
	})
	if err != nil {
		return err
	}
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
		if _, _, err := authorizeComment(r, tx, c, "delete", "comment"); err != nil {
			return err
		}
		// destroyWithCtx on a paranoid model: deletedAt is set and the event
		// is comments.delete, without a changeset.
		c.Set("deletedAt", types.NowDateTime())
		if err := tx.SaveWithContext(reqctx.WithoutEvent(r.Ctx), c); err != nil {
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
		if _, _, err := authorizeComment(r, tx, c, action, "update"); err != nil {
			return err
		}
		if err := change(c); err != nil {
			return err
		}
		updatedAt := c.GetDateTime("updatedAt")
		if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), c); err != nil {
			return err
		}
		return keepUpdatedAt(tx, c, updatedAt)
	})
	if err != nil {
		return err
	}
	return respond(r, []*core.Record{c}, nil, nil)
}
