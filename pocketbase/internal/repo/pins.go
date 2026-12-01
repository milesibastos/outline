package repo

import (
	"context"
	"fmt"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/fractional"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// PinMax is the most documents pinned to one collection or to the home
// screen (PinValidation.max in shared/validations.ts).
const PinMax = 8

// ErrPinLimit is returned when a destination already has PinMax pins.
var ErrPinLimit = fmt.Errorf("You cannot pin more than %d documents", PinMax)

// Pin is a document pinned to a collection, or to the team's home screen
// when CollectionID is empty.
type Pin struct {
	ID           string
	DocumentID   string
	CollectionID string
	TeamID       string
	CreatedByID  string
	Index        string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// PinRepository reads and writes pins.
type PinRepository interface {
	Get(ctx context.Context, id string) (*Pin, error)
	// List lists a destination's pins by index, in byte order.
	List(ctx context.Context, teamID, collectionID string, page Page) ([]*Pin, error)
	Count(ctx context.Context, teamID, collectionID string) (int, error)
	// FindOrCreate returns the pin of the document in the same destination,
	// or creates it from p. The create fails with ErrPinLimit when the
	// destination is full.
	FindOrCreate(ctx context.Context, p Pin) (*Pin, bool, error)
	Update(ctx context.Context, p *Pin) error
	Delete(ctx context.Context, p *Pin) error
}

type pinRepo struct{ app core.App }

func (r *pinRepo) Get(ctx context.Context, id string) (*Pin, error) {
	rec, err := r.app.FindRecordById("pins", id)
	if err != nil {
		return nil, notFound("pin", id, err)
	}
	return toPin(rec), nil
}

func (r *pinRepo) List(ctx context.Context, teamID, collectionID string, page Page) ([]*Pin, error) {
	recs, err := r.app.FindRecordsByFilter("pins", "teamId = {:t} && outlineCollectionId = {:c}",
		"index,-updatedAt", page.Limit, page.Offset, dbx.Params{"t": teamID, "c": collectionID})
	if err != nil {
		return nil, err
	}
	out := make([]*Pin, len(recs))
	for i, rec := range recs {
		out[i] = toPin(rec)
	}
	return out, nil
}

func (r *pinRepo) Count(ctx context.Context, teamID, collectionID string) (int, error) {
	n, err := r.app.CountRecords("pins", dbx.HashExp{"teamId": teamID, "outlineCollectionId": collectionID})
	return int(n), err
}

func (r *pinRepo) FindOrCreate(ctx context.Context, p Pin) (*Pin, bool, error) {
	rec, err := r.app.FindFirstRecordByFilter("pins",
		"teamId = {:t} && outlineCollectionId = {:c} && documentId = {:d}",
		dbx.Params{"t": p.TeamID, "c": p.CollectionID, "d": p.DocumentID})
	if err == nil {
		return toPin(rec), false, nil
	}
	if !isNoRows(err) {
		return nil, false, err
	}
	if rec, err = newRecord(r.app, "pins"); err != nil {
		return nil, false, err
	}
	fromPin(rec, &p)
	if err := r.app.SaveWithContext(ctx, rec); err != nil {
		return nil, false, err
	}
	return toPin(rec), true, nil
}

func (r *pinRepo) Update(ctx context.Context, p *Pin) error {
	rec, err := r.app.FindRecordById("pins", p.ID)
	if err != nil {
		return notFound("pin", p.ID, err)
	}
	fromPin(rec, p)
	if err := r.app.SaveWithContext(ctx, rec); err != nil {
		return err
	}
	*p = *toPin(rec)
	return nil
}

func (r *pinRepo) Delete(ctx context.Context, p *Pin) error {
	rec, err := r.app.FindRecordById("pins", p.ID)
	if err != nil {
		return notFound("pin", p.ID, err)
	}
	return r.app.DeleteWithContext(ctx, rec)
}

func toPin(rec *core.Record) *Pin {
	return &Pin{
		ID:           rec.Id,
		DocumentID:   rec.GetString("documentId"),
		CollectionID: rec.GetString("outlineCollectionId"),
		TeamID:       rec.GetString("teamId"),
		CreatedByID:  rec.GetString("createdById"),
		Index:        rec.GetString("index"),
		CreatedAt:    rec.GetDateTime("createdAt").Time(),
		UpdatedAt:    rec.GetDateTime("updatedAt").Time(),
	}
}

func fromPin(rec *core.Record, p *Pin) {
	rec.Set("documentId", p.DocumentID)
	rec.Set("outlineCollectionId", p.CollectionID)
	rec.Set("teamId", p.TeamID)
	rec.Set("createdById", p.CreatedByID)
	rec.Set("index", p.Index)
}

// checkPinLimit is the port of Pin's BeforeCreate hook (checkLimit). Outline
// takes pg_advisory_xact_lock("pins:<team>:<collection>") so that concurrent
// requests cannot all read the same count; here the count is read through
// e.App, which is the transaction holding SQLite's only write slot.
func checkPinLimit(e *core.RecordEvent) error {
	n, err := e.App.CountRecords("pins", dbx.HashExp{
		"teamId":              e.Record.GetString("teamId"),
		"outlineCollectionId": e.Record.GetString("outlineCollectionId"),
	})
	if err != nil {
		return err
	}
	if n >= PinMax {
		return ErrPinLimit
	}
	return e.Next()
}

// CreatePin pins a document to a collection, or to the home screen when
// collectionID is empty, at the end unless an index is given
// (server/commands/pinCreator.ts).
func (s *Store) CreatePin(ctx context.Context, documentID, collectionID, index string) (*Pin, error) {
	actor, _ := reqctx.ActorFrom(ctx)
	ctx = audited(ctx)
	var pin *Pin
	err := s.InTx(func(tx *Store) error {
		if index == "" {
			// the last pin: the highest index, and the oldest among equals
			recs, err := tx.app.FindRecordsByFilter("pins", "teamId = {:t} && outlineCollectionId = {:c}",
				"-index,updatedAt", 1, 0, dbx.Params{"t": actor.TeamID, "c": collectionID})
			if err != nil {
				return err
			}
			after := ""
			if len(recs) > 0 {
				after = recs[0].GetString("index")
			}
			if index, err = fractional.Between(after, ""); err != nil {
				return err
			}
		}
		var err error
		pin, _, err = tx.Pins().FindOrCreate(ctx, Pin{
			DocumentID: documentID, CollectionID: collectionID, TeamID: actor.TeamID,
			CreatedByID: actor.UserID, Index: index,
		})
		return err
	})
	return pin, err
}

// UpdatePin moves a pin (pins.update).
func (s *Store) UpdatePin(ctx context.Context, id, index string) (*Pin, error) {
	actor, _ := reqctx.ActorFrom(ctx)
	ctx = audited(ctx)
	var pin *Pin
	err := s.InTx(func(tx *Store) error {
		var err error
		if pin, err = tx.Pins().Get(ctx, id); err != nil {
			return err
		}
		if pin.TeamID != actor.TeamID { // stands in for the pin policies
			return ErrForbidden
		}
		pin.Index = index
		return tx.Pins().Update(ctx, pin)
	})
	return pin, err
}

// DeletePin unpins a document (pins.delete).
func (s *Store) DeletePin(ctx context.Context, id string) error {
	actor, _ := reqctx.ActorFrom(ctx)
	ctx = audited(ctx)
	return s.InTx(func(tx *Store) error {
		pin, err := tx.Pins().Get(ctx, id)
		if err != nil {
			return err
		}
		if pin.TeamID != actor.TeamID {
			return ErrForbidden
		}
		return tx.Pins().Delete(ctx, pin)
	})
}
