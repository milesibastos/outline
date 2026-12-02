package comments

import (
	"errors"
	"unicode"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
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
	for _, r := range emoji {
		if isEmoji(r) {
			return emoji, false, nil
		}
	}
	return "", false, api.ValidationError("emoji: Invalid input")
}

// isEmoji approximates the emoji-regex package the Node server validates
// with: pictographs, symbols and regional indicators shown as emoji.
func isEmoji(r rune) bool {
	switch {
	case r >= 0x1F000 && r <= 0x1FAFF, // pictographs, emoticons, flags
		r >= 0x2600 && r <= 0x27BF, // miscellaneous symbols and dingbats
		r >= 0x2300 && r <= 0x23FF, // technical (watch, hourglass)
		r >= 0x2B00 && r <= 0x2BFF, // arrows, stars, circles
		r == 0x00A9, r == 0x00AE, r == 0x203C, r == 0x2049, r == 0x2122, r == 0x2139,
		r >= 0x2194 && r <= 0x21AA, r == 0x24C2, r >= 0x25AA && r <= 0x25FE,
		r == 0x3030, r == 0x303D, r == 0x3297, r == 0x3299:
		return unicode.IsPrint(r)
	}
	return false
}

// reactionTarget finds the comment of comments.add_reaction and
// remove_reaction and checks the actor may comment on its document and take
// the action on the comment.
func reactionTarget(r *service.Request, app core.App, id, action string) (*core.Record, error) {
	c, err := findComment(app, id)
	if err != nil {
		return nil, err
	}
	if _, err := loadDocument(r, app, c.GetString("documentId"), "comment"); err != nil {
		return nil, err
	}
	users, err := commentUsers(app, []*core.Record{c})
	if err != nil {
		return nil, err
	}
	if !policy.CanComment(r.Actor, action, c, users[c.GetString("createdById")]) {
		return nil, api.AuthorizationError()
	}
	return c, nil
}

func (h *handlers) addReaction(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	emoji, custom, err := readEmoji(b)
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if _, err := reactionTarget(r, tx, id, "addReaction"); err != nil {
			return err
		}
		if custom {
			e, err := tx.FindRecordById("emojis", emoji)
			if err != nil || !policy.CanReadEmoji(r.Actor, e) {
				return api.AuthorizationError()
			}
		}
		return repo.New(tx).AddReaction(r.Ctx, id, emoji)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

func (h *handlers) removeReaction(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	emoji, _, err := readEmoji(b)
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if _, err := reactionTarget(r, tx, id, "removeReaction"); err != nil {
			return err
		}
		// A missing reaction is authorize(user, "delete", null). The store
		// removes the actor's own reaction, so the owner check holds.
		err := repo.New(tx).RemoveReaction(r.Ctx, id, emoji)
		if errors.Is(err, repo.ErrNotFound) {
			return api.AuthorizationError()
		}
		return err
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
	if _, _, err := authorizeComment(r, app, c, "readReaction", "read"); err != nil {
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
