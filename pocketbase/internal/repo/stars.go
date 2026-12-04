package repo

import (
	"context"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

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

	rec *core.Record // the record it was read from, reused on write
}

// StarRepository reads and writes stars.
type StarRepository interface {
	Get(ctx context.Context, id string) (*Star, error)

	// ListByUser lists a user's stars by index, in byte order, with stars
	// without an index last.
	ListByUser(ctx context.Context, userID string, page Page) ([]*Star, error)

	// FindOrCreate returns the user's star of the same document or
	// collection, or creates it from s. index is called only when creating
	// and s.Index is empty.
	FindOrCreate(ctx context.Context, s Star, index func() (string, error)) (*Star, error)
	Update(ctx context.Context, s *Star) error
	Delete(ctx context.Context, s *Star) error
}

// CreateStar stars a document or a collection for the actor, at the top of
// their list unless an index is given (server/commands/starCreator.ts).
func (s *Store) CreateStar(ctx context.Context, documentID, collectionID, index string) (*Star, error) {
	actor, _ := reqctx.ActorFrom(ctx)
	ctx = audited(ctx)
	var star *Star
	err := s.InTx(func(tx *Store) error {
		var err error
		star, err = tx.Stars().FindOrCreate(ctx, Star{
			UserID: actor.UserID, DocumentID: documentID, CollectionID: collectionID, Index: index,
		}, func() (string, error) {
			first, err := EdgeIndex(tx.app, "stars", dbx.HashExp{"userId": actor.UserID},
				"[[index]] ASC", "[[updatedAt]] DESC")
			if err != nil {
				return "", err
			}
			return fractional.Between("", first)
		})
		return err
	})
	return star, err
}

// UpdateStar moves one of the actor's stars (stars.update).
func (s *Store) UpdateStar(ctx context.Context, id, index string) (*Star, error) {
	ctx = audited(ctx)
	var star *Star
	err := s.InTx(func(tx *Store) error {
		var err error
		if star, err = tx.ownStar(ctx, id); err != nil {
			return err
		}

		// Like Sequelize's save, an unchanged star is neither written nor audited.
		if star.Index == index {
			return nil
		}
		star.Index = index
		return tx.Stars().Update(ctx, star)
	})
	return star, err
}

// DeleteStar removes one of the actor's stars (stars.delete).
func (s *Store) DeleteStar(ctx context.Context, id string) error {
	ctx = audited(ctx)
	return s.InTx(func(tx *Store) error {
		star, err := tx.ownStar(ctx, id)
		if err != nil {
			return err
		}
		return tx.Stars().Delete(ctx, star)
	})
}

type starRepo struct{ app core.App }

func (r *starRepo) Get(ctx context.Context, id string) (*Star, error) {
	rec, err := load(r.app, nil, "stars", id)
	if err != nil {
		return nil, err
	}
	return ToStar(rec), nil
}

func (r *starRepo) ListByUser(ctx context.Context, userID string, page Page) ([]*Star, error) {
	q := r.app.RecordQuery("stars").AndWhere(dbx.HashExp{"userId": userID}).
		OrderBy(indexLast, "[[index]] ASC", "[[updatedAt]] DESC").Offset(int64(page.Offset))
	if page.Limit > 0 {
		q.Limit(int64(page.Limit))
	}
	var recs []*core.Record
	if err := q.All(&recs); err != nil {
		return nil, err
	}
	return mapRecords(recs, ToStar), nil
}

func (r *starRepo) FindOrCreate(ctx context.Context, s Star, index func() (string, error)) (*Star, error) {
	// Empty relations are stored as '', so one expression covers both the
	// document and the collection case.
	rec, err := findOrCreate(ctx, r.app, "stars",
		"userId = {:u} && documentId = {:d} && outlineCollectionId = {:c}",
		dbx.Params{"u": s.UserID, "d": s.DocumentID, "c": s.CollectionID},
		func(rec *core.Record) error {
			if s.Index == "" && index != nil {
				var err error
				if s.Index, err = index(); err != nil {
					return err
				}
			}
			fromStar(rec, &s)
			return nil
		})
	if err != nil {
		return nil, err
	}
	return ToStar(rec), nil
}

func (r *starRepo) Update(ctx context.Context, s *Star) error {
	rec, err := load(r.app, s.rec, "stars", s.ID)
	if err != nil {
		return err
	}
	fromStar(rec, s)
	if err := r.app.WithContext(ctx).Save(rec); err != nil {
		return err
	}
	*s = *ToStar(rec)
	return nil
}

func (r *starRepo) Delete(ctx context.Context, s *Star) error {
	rec, err := load(r.app, s.rec, "stars", s.ID)
	if err != nil {
		return err
	}
	return r.app.WithContext(ctx).Delete(rec)
}

// ToStar reads a star from its record.
func ToStar(rec *core.Record) *Star {
	return &Star{
		ID:           rec.Id,
		UserID:       rec.GetString("userId"),
		DocumentID:   rec.GetString("documentId"),
		CollectionID: rec.GetString("outlineCollectionId"),
		Index:        rec.GetString("index"),
		CreatedAt:    rec.GetDateTime("createdAt").Time(),
		UpdatedAt:    rec.GetDateTime("updatedAt").Time(),
		rec:          rec,
	}
}

func fromStar(rec *core.Record, s *Star) {
	rec.Set("userId", s.UserID)
	rec.Set("documentId", s.DocumentID)
	rec.Set("outlineCollectionId", s.CollectionID)
	rec.Set("index", s.Index)
}

// ownStar reads one of the actor's stars. The read and the check (a stand-in
// for authorize(user, "update", star)) happen in the caller's transaction.
func (s *Store) ownStar(ctx context.Context, id string) (*Star, error) {
	actor, _ := reqctx.ActorFrom(ctx)
	star, err := s.Stars().Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if star.UserID != actor.UserID {
		return nil, ErrForbidden
	}
	return star, nil
}
