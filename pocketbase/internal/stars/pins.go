package stars

import (
	"errors"
	"net/http"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// pinIndexMessage is the index message of the pins.* schemas.
const pinIndexMessage = "must be between x20 to x7E ASCII"

func respondPin(r *service.Request, p *repo.Pin) error {
	return api.OK(r.E, map[string]any{
		"data":     present.Pin(p),
		"policies": []policy.Policy{policy.PinPolicy(r.Actor, p.ID, p.TeamID)},
	})
}

// --- pins.create -----------------------------------------------------------

func createPin(r *service.Request, b api.Body) error {
	if !b.Has("documentId") {
		return api.ValidationError("documentId: required")
	}
	documentID, err := readDocumentID(b, "documentId", "must be uuid or url slug")
	if err != nil {
		return err
	}
	collectionID, err := b.OptionalUUID("collectionId")
	if err != nil {
		return err
	}
	index, err := readIndex(b, false, pinIndexMessage)
	if err != nil {
		return err
	}

	var pin *repo.Pin
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := findDocument(r, tx, documentID)
		if err != nil {
			return err
		}
		if err := authorizeDocument(r, "read", d); err != nil {
			return err
		}
		if collectionID != "" {
			c, err := collections.Load(r, tx, collectionID, "pin", false)
			if err != nil {
				return err
			}
			if err := authorizeDocument(r, "pin", d); err != nil {
				return err
			}
			if d.GetString("outlineCollectionId") != c.Id {
				return api.ValidationError("Document must belong to the collection")
			}
		} else if err := authorizeDocument(r, "pinToHome", d); err != nil {
			return err
		}
		pin, err = repo.New(tx).CreatePin(r.Ctx, d.Id, collectionID, index)
		return err
	})
	if errors.Is(err, repo.ErrPinLimit) {
		return api.ValidationError("%s", err.Error())
	}
	if err != nil {
		return err
	}
	return respondPin(r, pin)
}

// --- pins.info -------------------------------------------------------------

func pinInfo(r *service.Request, b api.Body) error {
	documentID, err := b.ID("documentId")
	if err != nil {
		return err
	}
	collectionID, err := b.OptionalUUID("collectionId")
	if err != nil {
		return err
	}
	d, err := findDocument(r, r.E.App, documentID)
	if err != nil {
		return err
	}
	if err := authorizeDocument(r, "read", d); err != nil {
		return err
	}

	// There can be only one pin of a document in a destination, which holds
	// at most repo.PinMax pins.
	pins, err := repo.New(r.E.App).Pins().List(r.Ctx, r.Actor.TeamID(), collectionID, repo.Page{})
	if err != nil {
		return err
	}
	for _, p := range pins {
		if p.DocumentID == d.Id {
			return respondPin(r, p)
		}
	}
	return r.E.NoContent(http.StatusNoContent)
}

// --- pins.list -------------------------------------------------------------

func listPins(r *service.Request, b api.Body) error {
	collectionID, err := b.OptionalUUID("collectionId")
	if err != nil {
		return err
	}

	// Node validates this route's body before pagination(), so the limit
	// is read after it rather than with service.Route.Paginate.
	p, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	if collectionID != "" {
		if _, err := collections.Load(r, r.E.App, collectionID, "read", false); err != nil {
			return err
		}
	}
	pins, err := repo.New(r.E.App).Pins().List(r.Ctx, r.Actor.TeamID(), collectionID, repo.Page{Offset: p.Offset, Limit: p.Limit})
	if err != nil {
		return err
	}
	documentIDs := make([]string, len(pins))
	for i, pin := range pins {
		documentIDs[i] = pin.DocumentID
	}
	docs, err := readableDocuments(r, documentIDs, false)
	if err != nil {
		return err
	}

	// Pins are not scoped to document memberships, so only those of
	// documents the actor can read are returned.
	readable := make(map[string]bool, len(docs))
	for _, d := range docs {
		readable[d.Id] = true
	}
	var items []map[string]any
	var policies []policy.Policy
	for _, pin := range pins {
		if readable[pin.DocumentID] {
			items = append(items, present.Pin(pin))
			policies = append(policies, policy.PinPolicy(r.Actor, pin.ID, pin.TeamID))
		}
	}
	return respondList(r, p, "pins", items, docs, policies)
}

// --- pins.update and pins.delete -------------------------------------------

func updatePin(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	index, err := readIndex(b, true, pinIndexMessage)
	if err != nil {
		return err
	}
	var pin *repo.Pin
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if err := authorizePin(r, tx, id, "pin"); err != nil {
			return err
		}
		pin, err = repo.New(tx).UpdatePin(r.Ctx, id, index)
		return err
	})
	if err != nil {
		return err
	}
	return respondPin(r, pin)
}

func deletePin(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if err := authorizePin(r, tx, id, "unpin"); err != nil {
			return err
		}
		return repo.New(tx).DeletePin(r.Ctx, id)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// authorizePin authorizes a change to a pin, which must exist: on a
// collection pin, documentAction on its document; on a home pin, the pin
// policy (team admins).
func authorizePin(r *service.Request, tx core.App, id, documentAction string) error {
	pin, err := repo.New(tx).Pins().Get(r.Ctx, id)
	if err != nil {
		return err
	}
	if pin.CollectionID == "" {
		if !policy.CanPin(r.Actor, pin.TeamID) {
			return api.AuthorizationError()
		}
		return nil
	}
	d, err := findDocument(r, tx, pin.DocumentID)
	if err != nil {
		return err
	}
	return authorizeDocument(r, documentAction, d)
}
