package repo

import (
	"context"
	"slices"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// Reaction is a user's emoji reaction to a comment.
type Reaction struct {
	ID        string
	Emoji     string
	UserID    string
	CommentID string
	CreatedAt time.Time
	UpdatedAt time.Time

	rec *core.Record // the record it was read from, reused on write
}

// CommentReaction is one entry of the reactions summary cached on a comment
// (comments.reactions), which the app renders without loading reactions.
type CommentReaction struct {
	Emoji   string   `json:"emoji"`
	UserIDs []string `json:"userIds"`
}

// ReactionRepository reads and writes reactions.
type ReactionRepository interface {
	// Find returns the user's reaction with the emoji on the comment.
	Find(ctx context.Context, commentID, userID, emoji string) (*Reaction, error)

	// ListByComment lists a comment's reactions, newest first.
	ListByComment(ctx context.Context, commentID string, page Page) ([]*Reaction, error)
	FindOrCreate(ctx context.Context, r Reaction) (*Reaction, error)
	Delete(ctx context.Context, r *Reaction) error
}

// AddReaction reacts to a comment as the actor (comments.add_reaction). The
// reaction's own event is published but not stored, as in Outline, unless
// the caller passed reqctx.WithoutEvent.
func (s *Store) AddReaction(ctx context.Context, commentID, emoji string) error {
	actor, _ := reqctx.ActorFrom(ctx)
	if !reqctx.EventDisabled(ctx) {
		ctx = reqctx.WithEvent(ctx, reqctx.EventOptions{SkipPersist: true})
	}
	return s.InTx(func(tx *Store) error {
		_, err := tx.Reactions().FindOrCreate(ctx, Reaction{
			CommentID: commentID, UserID: actor.UserID, Emoji: emoji,
		})
		return err
	})
}

// RemoveReaction removes the actor's reaction (comments.remove_reaction).
// Like Outline, which destroys it without `WithCtx`, it writes no reaction
// event; the comment's remove_reaction event is still written.
func (s *Store) RemoveReaction(ctx context.Context, commentID, emoji string) error {
	actor, _ := reqctx.ActorFrom(ctx)
	return s.InTx(func(tx *Store) error {
		r, err := tx.Reactions().Find(ctx, commentID, actor.UserID, emoji)
		if err != nil {
			return err
		}
		return tx.Reactions().Delete(reqctx.WithoutEvent(ctx), r)
	})
}

type reactionRepo struct{ app core.App }

const reactionFilter = "commentId = {:c} && userId = {:u} && emoji = {:e}"

func (r *reactionRepo) Find(ctx context.Context, commentID, userID, emoji string) (*Reaction, error) {
	rec, err := r.app.FindFirstRecordByFilter("reactions", reactionFilter,
		dbx.Params{"c": commentID, "u": userID, "e": emoji})
	if err != nil {
		return nil, notFound("reaction", emoji, err)
	}
	return toReaction(rec), nil
}

func (r *reactionRepo) ListByComment(ctx context.Context, commentID string, page Page) ([]*Reaction, error) {
	recs, err := r.app.FindRecordsByFilter("reactions", "commentId = {:c}", "-createdAt",
		page.Limit, page.Offset, dbx.Params{"c": commentID})
	if err != nil {
		return nil, err
	}
	return mapRecords(recs, toReaction), nil
}

func (r *reactionRepo) FindOrCreate(ctx context.Context, in Reaction) (*Reaction, error) {
	rec, err := findOrCreate(ctx, r.app, "reactions", reactionFilter,
		dbx.Params{"c": in.CommentID, "u": in.UserID, "e": in.Emoji},
		func(rec *core.Record) error {
			rec.Set("emoji", in.Emoji)
			rec.Set("userId", in.UserID)
			rec.Set("commentId", in.CommentID)
			return nil
		})
	if err != nil {
		return nil, err
	}
	return toReaction(rec), nil
}

func (r *reactionRepo) Delete(ctx context.Context, in *Reaction) error {
	rec, err := load(r.app, in.rec, "reactions", in.ID)
	if err != nil {
		return err
	}
	return r.app.WithContext(ctx).Delete(rec)
}

func toReaction(rec *core.Record) *Reaction {
	return &Reaction{
		ID:        rec.Id,
		Emoji:     rec.GetString("emoji"),
		UserID:    rec.GetString("userId"),
		CommentID: rec.GetString("commentId"),
		CreatedAt: rec.GetDateTime("createdAt").Time(),
		UpdatedAt: rec.GetDateTime("updatedAt").Time(),
		rec:       rec,
	}
}

// updateCommentCache is the port of Reaction's AfterCreate and AfterDestroy
// hooks. Outline reads the comment with `lock: NO_KEY_UPDATE` so that two
// reactions at once cannot both write a summary missing the other; here
// e.App is the transaction holding the only write slot, which gives the same
// guarantee.
//
// The summary is written with a plain UPDATE rather than a record save:
// Outline saves it `silent`, leaving updatedAt alone, and PocketBase's
// autodate field has no such switch. The comment's audit event is then
// written explicitly.
func updateCommentCache(e *core.RecordEvent, pub events.Publisher, add bool) error {
	commentID := e.Record.GetString("commentId")
	emoji := e.Record.GetString("emoji")
	userID := e.Record.GetString("userId")

	comment, err := e.App.FindRecordById("comments", commentID)
	if err != nil {
		if isNoRows(err) {
			return nil // the comment is being deleted, and its reactions with it
		}
		return err
	}

	// Comment is paranoid in Outline, so its hook does not find a comment
	// that was soft deleted, and leaves it alone.
	if !comment.GetDateTime("deletedAt").IsZero() {
		return nil
	}

	var before []CommentReaction
	if err := comment.UnmarshalJSONField("reactions", &before); err != nil {
		return err
	}
	after := applyReaction(before, emoji, userID, add)

	ctx := e.App.Context()
	if _, err := e.App.NonconcurrentDB().Update("comments",
		dbx.Params{"reactions": types.JSONArray[CommentReaction](after)}, dbx.HashExp{"id": commentID}).
		WithContext(ctx).Execute(); err != nil {
		return err
	}

	// Outline saves the comment with saveWithCtx, which always writes an
	// event, even when the reaction itself is destroyed without one. Writes
	// with no actor, such as the cascade when a user is deleted (which
	// Postgres does without running hooks at all), keep the summary right
	// but write no event.
	if _, ok := reqctx.ActorFrom(ctx); !ok {
		return nil
	}
	name := "remove_reaction"
	if add {
		name = "add_reaction"
	}
	ctx = reqctx.WithEvent(ctx, reqctx.EventOptions{Name: name, Data: map[string]any{"emoji": emoji}})
	comment.Set("reactions", after)
	return events.Record(ctx, e.App, pub, comment, "update", &events.Changes{
		Attributes: map[string]any{"reactions": after},
		Previous:   map[string]any{"reactions": before},
	})
}

func applyReaction(in []CommentReaction, emoji, userID string, add bool) []CommentReaction {
	out := make([]CommentReaction, 0, len(in)+1)
	found := false
	for _, r := range in {
		r.UserIDs = slices.Clone(r.UserIDs)
		if r.Emoji == emoji {
			found = true
			if add {
				if !slices.Contains(r.UserIDs, userID) {
					r.UserIDs = append(r.UserIDs, userID)
				}
			} else {
				r.UserIDs = slices.DeleteFunc(r.UserIDs, func(id string) bool { return id == userID })
				if len(r.UserIDs) == 0 {
					continue
				}
			}
		}
		out = append(out, r)
	}
	if add && !found {
		out = append(out, CommentReaction{Emoji: emoji, UserIDs: []string{userID}})
	}
	return out
}
