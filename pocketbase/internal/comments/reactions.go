package comments

import (
	"database/sql"
	"errors"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// readEmoji reads the emoji of a reaction (zodEmojiType): a custom emoji's
// uuid, or text with an emoji in it. custom reports a uuid.
func readEmoji(b api.Body) (emoji string, custom bool, err error) {
	emoji, err = b.Required("emoji")
	if err != nil {
		return "", false, err
	}
	if id, ok := urls.CanonicalUUID(emoji); ok {
		return id, true, nil
	}
	if content.HasEmoji(emoji) {
		return emoji, false, nil
	}
	return "", false, api.ValidationError("emoji: Invalid input")
}

func (h *handlers) addReaction(r *service.Request, b api.Body) error {
	return h.react(r, b, "addReaction", func(tx core.App, id, emoji string, custom bool) error {
		if custom {
			e, err := tx.FindRecordById("emojis", emoji)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if e == nil || !policy.CanReadEmoji(r.Actor, e) {
				return api.AuthorizationError()
			}
		}
		return repo.New(tx).AddReaction(r.Ctx, id, emoji)
	})
}

func (h *handlers) removeReaction(r *service.Request, b api.Body) error {
	return h.react(r, b, "removeReaction", func(tx core.App, id, emoji string, _ bool) error {
		// A missing reaction is authorize(user, "delete", null). The store
		// removes the actor's own reaction, so the owner check holds.
		err := repo.New(tx).RemoveReaction(r.Ctx, id, emoji)
		if errors.Is(err, repo.ErrNotFound) {
			return api.AuthorizationError()
		}
		return err
	})
}

// react is comments.add_reaction and remove_reaction: the actor must be
// able to comment on the document and take the action on the comment.
func (h *handlers) react(r *service.Request, b api.Body, action string, write func(tx core.App, id, emoji string, custom bool) error) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	emoji, custom, err := readEmoji(b)
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		c, err := findComment(tx, id)
		if err != nil {
			return err
		}
		if _, err := authorizeComment(r, tx, c, action, "comment"); err != nil {
			return err
		}
		return write(tx, id, emoji, custom)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// listReactions is reactions.list: a comment's reactions, newest first,
// from users who were not deleted.
func (h *handlers) listReactions(r *service.Request, b api.Body) error {
	commentID, err := b.UUID("commentId")
	if err != nil {
		return err
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	app := r.E.App
	c, err := findComment(app, commentID)
	if err != nil {
		return err
	}
	if _, err := authorizeComment(r, app, c, "readReaction", "read"); err != nil {
		return err
	}

	where := dbx.And(
		dbx.HashExp{"reactions.commentId": commentID},
		dbx.NewExp("EXISTS (SELECT 1 FROM {{users}} WHERE [[users.id]] = [[reactions.userId]] AND [[users.deletedAt]] = '')"),
	)
	var reactions []*core.Record
	err = app.RecordQuery("reactions").AndWhere(where).OrderBy("[[reactions.createdAt]] DESC").
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).All(&reactions)
	if err != nil {
		return err
	}
	var total int
	if err := app.DB().Select("count(*)").From("reactions").AndWhere(where).Row(&total); err != nil {
		return err
	}
	userIDs := make([]string, len(reactions))
	for i, re := range reactions {
		userIDs[i] = re.GetString("userId")
	}
	users, err := present.ByID(app, "users", userIDs)
	if err != nil {
		return err
	}
	data := make([]map[string]any, len(reactions))
	for i, re := range reactions {
		data[i] = present.Reaction(re, users[re.GetString("userId")])
	}
	return api.OK(r.E, map[string]any{"data": data, "pagination": page.Page(total)})
}
