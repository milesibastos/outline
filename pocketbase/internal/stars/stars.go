package stars

import (
	"errors"
	"slices"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// starIndexMessage is ValidateIndex.message.
const starIndexMessage = "Must be between x20 to x7E ASCII"

func respondStar(r *service.Request, s *repo.Star) error {
	return api.OK(r.E, map[string]any{
		"data":     present.Star(s),
		"policies": []policy.Policy{policy.StarPolicy(r.Actor, s.ID, s.UserID)},
	})
}

// --- stars.create ----------------------------------------------------------

func createStar(r *service.Request, b api.Body) error {
	documentID, err := readDocumentID(b, "documentId", "Must be uuid or url slug")
	if err != nil {
		return err
	}

	// collectionId is optional() but not nullable.
	var collectionID string
	if b.Has("collectionId") {
		if collectionID, err = b.UUID("collectionId"); err != nil {
			return err
		}
	}
	index, err := readIndex(b, false, starIndexMessage)
	if err != nil {
		return err
	}
	if documentID == "" && collectionID == "" {
		return api.ValidationError("body: One of documentId or collectionId is required")
	}

	var star *repo.Star
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		var docID, colID string
		if documentID != "" {
			d, err := findDocument(r, tx, documentID)
			if err != nil {
				return err
			}
			if err := authorizeDocument(r, "star", d); err != nil {
				return err
			}
			docID = d.Id
		}
		if collectionID != "" {
			c, err := collections.Load(r, tx, collectionID, "star", false)
			if err != nil {
				return err
			}

			// starCreator finds the star by its document when there is
			// one, so the collection is not stored with a document.
			if docID == "" {
				colID = c.Id
			}
		}
		star, err = repo.New(tx).CreateStar(r.Ctx, docID, colID, index)
		return err
	})
	if err != nil {
		return err
	}
	return respondStar(r, star)
}

// --- stars.list ------------------------------------------------------------

func listStars(r *service.Request, b api.Body) error {
	p, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	userID := r.Actor.ID()
	stars, err := repo.New(r.E.App).Stars().ListByUser(r.Ctx, userID, repo.Page{Offset: p.Offset, Limit: p.Limit})
	if err != nil {
		return err
	}

	if slices.ContainsFunc(stars, func(s *repo.Star) bool { return s.Index == "" }) {
		indexes, err := repo.New(r.E.App).IndexStars(r.Ctx, userID)
		if err != nil {
			return err
		}
		for _, s := range stars {
			s.Index = indexes[s.ID]
		}
	}

	var documentIDs []string
	for _, s := range stars {
		if s.DocumentID != "" {
			documentIDs = append(documentIDs, s.DocumentID)
		}
	}
	docs, err := readableDocuments(r, documentIDs, true)
	if err != nil {
		return err
	}

	items := make([]map[string]any, len(stars))
	policies := make([]policy.Policy, len(stars))
	for i, s := range stars {
		items[i] = present.Star(s)
		policies[i] = policy.StarPolicy(r.Actor, s.ID, s.UserID)
	}
	return respondList(r, p, "stars", items, docs, policies)
}

// --- stars.update and stars.delete -----------------------------------------

func updateStar(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	index, err := readIndex(b, true, starIndexMessage)
	if err != nil {
		return err
	}
	star, err := repo.New(r.E.App).UpdateStar(r.Ctx, id, index)
	if err != nil {
		return starError(err)
	}
	return respondStar(r, star)
}

func deleteStar(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	if err := repo.New(r.E.App).DeleteStar(r.Ctx, id); err != nil {
		return starError(err)
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// starError is authorize(user, action, star) for a star that is missing,
// which Outline refuses rather than reporting it not found.
func starError(err error) error {
	if errors.Is(err, repo.ErrNotFound) {
		return api.AuthorizationError()
	}
	return err
}
