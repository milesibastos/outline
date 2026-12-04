package comments

import (
	"database/sql"
	"errors"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
)

// bindHooks binds the Comment model's hooks, so every writer of a comment
// gets them: a reply belongs to a thread root in the same document and
// takes its resolved state; resolving or deleting a root does the same to
// its replies.
func bindHooks(app core.App) {
	app.OnRecordCreate(commentsName).BindFunc(func(e *core.RecordEvent) error {
		if err := validateParentComment(e.App, e.Record); err != nil {
			return err
		}
		return e.Next()
	})
	app.OnRecordUpdate(commentsName).BindFunc(func(e *core.RecordEvent) error {
		orig := e.Record.Original()
		if err := e.Next(); err != nil {
			return err
		}
		return cascadeToReplies(e.App, e.Record, orig)
	})
}

// validateParentComment is Comment.validateParentComment: a thread is never
// more than one level deep, and a reply on a resolved thread is created
// resolved, so resolvedAt alone tells whether a thread is resolved.
func validateParentComment(app core.App, c *core.Record) error {
	parentID := c.GetString("parentCommentId")
	if parentID == "" {
		return nil
	}
	parent := &core.Record{}
	err := app.RecordQuery(commentsName).AndWhere(dbx.HashExp{
		"id": parentID, "documentId": c.GetString("documentId"), "deletedAt": "",
	}).Limit(1).One(parent)
	if errors.Is(err, sql.ErrNoRows) {
		return api.ValidationError("Parent comment must belong to the same document")
	}
	if err != nil {
		return err
	}
	if parent.GetString("parentCommentId") != "" {
		return api.ValidationError("Cannot reply to a reply")
	}
	if c.GetDateTime("resolvedAt").IsZero() && !parent.GetDateTime("resolvedAt").IsZero() {
		c.Set("resolvedAt", parent.GetDateTime("resolvedAt"))
		c.Set("resolvedById", parent.GetString("resolvedById"))
	}
	return nil
}

// cascadeToReplies is Comment.cascadeResolvedToReplies and
// deleteChildComments: a thread root's replies take its resolved state, and
// are deleted with it. Outline updates them in bulk without hooks.
func cascadeToReplies(app core.App, c, orig *core.Record) error {
	if c.GetString("parentCommentId") != "" {
		return nil
	}
	now := types.NowDateTime().String()
	var set dbx.Params
	switch {
	case c.GetString("deletedAt") != "" && orig.GetString("deletedAt") == "":
		// A bulk paranoid destroy only sets deletedAt.
		set = dbx.Params{"deletedAt": now}
	case c.GetString("resolvedAt") != orig.GetString("resolvedAt"):
		set = dbx.Params{
			"resolvedAt":   c.GetString("resolvedAt"),
			"resolvedById": c.GetString("resolvedById"),
			"updatedAt":    now,
		}
	default:
		return nil
	}
	_, err := app.NonconcurrentDB().Update(commentsName, set, dbx.HashExp{
		"parentCommentId": c.Id, "documentId": c.GetString("documentId"), "deletedAt": "",
	}).Execute()
	return err
}
