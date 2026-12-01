package repo

import (
	"context"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/fractional"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// Star is a document or collection a user starred.
type Star struct {
	ID           string
	UserID       string
	DocumentID   string
	CollectionID string
	Index        string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// StarRepository reads and writes stars.
type StarRepository interface {
	Get(ctx context.Context, id string) (*Star, error)
	// ListByUser lists a user's stars by index, in byte order.
	ListByUser(ctx context.Context, userID string, page Page) ([]*Star, error)
	// FindOrCreate returns the user's star of the same document or
	// collection, or creates it from s.
	FindOrCreate(ctx context.Context, s Star) (*Star, bool, error)
	Update(ctx context.Context, s *Star) error
	Delete(ctx context.Context, s *Star) error
}

type starRepo struct{ app core.App }

func (r *starRepo) Get(ctx context.Context, id string) (*Star, error) {
	rec, err := r.app.FindRecordById("stars", id)
	if err != nil {
		return nil, notFound("star", id, err)
	}
	return toStar(rec), nil
}

func (r *starRepo) ListByUser(ctx context.Context, userID string, page Page) ([]*Star, error) {
	recs, err := r.app.FindRecordsByFilter("stars", "userId = {:u}", "index,-updatedAt",
		page.Limit, page.Offset, dbx.Params{"u": userID})
	if err != nil {
		return nil, err
	}
	out := make([]*Star, len(recs))
	for i, rec := range recs {
		out[i] = toStar(rec)
	}
	return out, nil
}

func (r *starRepo) FindOrCreate(ctx context.Context, s Star) (*Star, bool, error) {
	// Empty relations are stored as '', so one expression covers both the
	// document and the collection case.
	rec, err := r.app.FindFirstRecordByFilter("stars",
		"userId = {:u} && documentId = {:d} && outlineCollectionId = {:c}",
		dbx.Params{"u": s.UserID, "d": s.DocumentID, "c": s.CollectionID})
	if err == nil {
		return toStar(rec), false, nil
	}
	if !isNoRows(err) {
		return nil, false, err
	}
	rec, err = newRecord(r.app, "stars")
	if err != nil {
		return nil, false, err
	}
	fromStar(rec, &s)
	if err := r.app.SaveWithContext(ctx, rec); err != nil {
		return nil, false, err
	}
	return toStar(rec), true, nil
}

func (r *starRepo) Update(ctx context.Context, s *Star) error {
	rec, err := r.app.FindRecordById("stars", s.ID)
	if err != nil {
		return notFound("star", s.ID, err)
	}
	fromStar(rec, s)
	if err := r.app.SaveWithContext(ctx, rec); err != nil {
		return err
	}
	*s = *toStar(rec)
	return nil
}

func (r *starRepo) Delete(ctx context.Context, s *Star) error {
	rec, err := r.app.FindRecordById("stars", s.ID)
	if err != nil {
		return notFound("star", s.ID, err)
	}
	return r.app.DeleteWithContext(ctx, rec)
}

func toStar(rec *core.Record) *Star {
	return &Star{
		ID:           rec.Id,
		UserID:       rec.GetString("userId"),
		DocumentID:   rec.GetString("documentId"),
		CollectionID: rec.GetString("outlineCollectionId"),
		Index:        rec.GetString("index"),
		CreatedAt:    rec.GetDateTime("createdAt").Time(),
		UpdatedAt:    rec.GetDateTime("updatedAt").Time(),
	}
}

func fromStar(rec *core.Record, s *Star) {
	rec.Set("userId", s.UserID)
	rec.Set("documentId", s.DocumentID)
	rec.Set("outlineCollectionId", s.CollectionID)
	rec.Set("index", s.Index)
}

// CreateStar stars a document or a collection for the actor, at the top of
// their list unless an index is given (server/commands/starCreator.ts).
func (s *Store) CreateStar(ctx context.Context, documentID, collectionID, index string) (*Star, error) {
	actor, _ := reqctx.ActorFrom(ctx)
	ctx = audited(ctx)
	var star *Star
	err := s.InTx(func(tx *Store) error {
		if index == "" {
			first, err := tx.Stars().ListByUser(ctx, actor.UserID, Page{Limit: 1})
			if err != nil {
				return err
			}
			before := ""
			if len(first) > 0 {
				before = first[0].Index
			}
			if index, err = fractional.Between("", before); err != nil {
				return err
			}
		}
		var err error
		star, _, err = tx.Stars().FindOrCreate(ctx, Star{
			UserID: actor.UserID, DocumentID: documentID, CollectionID: collectionID, Index: index,
		})
		return err
	})
	return star, err
}

// UpdateStar moves one of the actor's stars (stars.update).
func (s *Store) UpdateStar(ctx context.Context, id, index string) (*Star, error) {
	actor, _ := reqctx.ActorFrom(ctx)
	ctx = audited(ctx)
	var star *Star
	err := s.InTx(func(tx *Store) error {
		var err error
		if star, err = tx.Stars().Get(ctx, id); err != nil {
			return err
		}
		// stands in for authorize(user, "update", star); the read and the
		// check happen in the same transaction as the write.
		if star.UserID != actor.UserID {
			return ErrForbidden
		}
		star.Index = index
		return tx.Stars().Update(ctx, star)
	})
	return star, err
}

// DeleteStar removes one of the actor's stars (stars.delete).
func (s *Store) DeleteStar(ctx context.Context, id string) error {
	actor, _ := reqctx.ActorFrom(ctx)
	ctx = audited(ctx)
	return s.InTx(func(tx *Store) error {
		star, err := tx.Stars().Get(ctx, id)
		if err != nil {
			return err
		}
		if star.UserID != actor.UserID {
			return ErrForbidden
		}
		return tx.Stars().Delete(ctx, star)
	})
}
