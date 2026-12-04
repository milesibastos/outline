package repo

import (
	"context"
	"fmt"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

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

	rec *core.Record // the record it was read from, reused on write
}

// PinRepository reads and writes pins.
type PinRepository interface {
	Get(ctx context.Context, id string) (*Pin, error)

	// List lists a destination's pins by index, in byte order, with pins
	// without an index last.
	List(ctx context.Context, teamID, collectionID string, page Page) ([]*Pin, error)
	Count(ctx context.Context, teamID, collectionID string) (int, error)

	// FindOrCreate returns the pin of the document in the same destination,
	// or creates it from p. index is called only when creating and p.Index
	// is empty. The create fails with ErrPinLimit when the destination is
	// full.
	FindOrCreate(ctx context.Context, p Pin, index func() (string, error)) (*Pin, error)
	Update(ctx context.Context, p *Pin) error
	Delete(ctx context.Context, p *Pin) error
}

// CreatePin pins a document to a collection, or to the home screen when
// collectionID is empty, at the end unless an index is given
// (server/commands/pinCreator.ts).
func (s *Store) CreatePin(ctx context.Context, documentID, collectionID, index string) (*Pin, error) {
	actor, _ := reqctx.ActorFrom(ctx)
	ctx = audited(ctx)
	var pin *Pin
	err := s.InTx(func(tx *Store) error {
		var err error
		pin, err = tx.Pins().FindOrCreate(ctx, Pin{
			DocumentID: documentID, CollectionID: collectionID, TeamID: actor.TeamID,
			CreatedByID: actor.UserID, Index: index,
		}, func() (string, error) {
			// after the last pin: the highest index, and the oldest among equals
			last, err := EdgeIndex(tx.app, "pins", destination(actor.TeamID, collectionID),
				"[[index]] DESC", "[[updatedAt]] ASC")
			if err != nil {
				return "", err
			}
			return fractional.Between(last, "")
		})
		return err
	})
	return pin, err
}

// UpdatePin moves a pin (pins.update).
func (s *Store) UpdatePin(ctx context.Context, id, index string) (*Pin, error) {
	ctx = audited(ctx)
	var pin *Pin
	err := s.InTx(func(tx *Store) error {
		var err error
		if pin, err = tx.teamPin(ctx, id); err != nil {
			return err
		}

		// Like Sequelize's save, an unchanged pin is neither written nor audited.
		if pin.Index == index {
			return nil
		}
		pin.Index = index
		return tx.Pins().Update(ctx, pin)
	})
	return pin, err
}

// DeletePin unpins a document (pins.delete).
func (s *Store) DeletePin(ctx context.Context, id string) error {
	ctx = audited(ctx)
	return s.InTx(func(tx *Store) error {
		pin, err := tx.teamPin(ctx, id)
		if err != nil {
			return err
		}
		return tx.Pins().Delete(ctx, pin)
	})
}

type pinRepo struct{ app core.App }

// destination selects the pins of one collection, or of the home screen.
func destination(teamID, collectionID string) dbx.HashExp {
	return dbx.HashExp{"teamId": teamID, "outlineCollectionId": collectionID}
}

func (r *pinRepo) Get(ctx context.Context, id string) (*Pin, error) {
	rec, err := load(r.app, nil, "pins", id)
	if err != nil {
		return nil, err
	}
	return ToPin(rec), nil
}

func (r *pinRepo) List(ctx context.Context, teamID, collectionID string, page Page) ([]*Pin, error) {
	q := r.app.RecordQuery("pins").AndWhere(destination(teamID, collectionID)).
		OrderBy(indexLast, "[[index]] ASC", "[[updatedAt]] DESC").Offset(int64(page.Offset))
	if page.Limit > 0 {
		q.Limit(int64(page.Limit))
	}
	var recs []*core.Record
	if err := q.All(&recs); err != nil {
		return nil, err
	}
	return mapRecords(recs, ToPin), nil
}

func (r *pinRepo) Count(ctx context.Context, teamID, collectionID string) (int, error) {
	n, err := r.app.CountRecords("pins", destination(teamID, collectionID))
	return int(n), err
}

func (r *pinRepo) FindOrCreate(ctx context.Context, p Pin, index func() (string, error)) (*Pin, error) {
	rec, err := findOrCreate(ctx, r.app, "pins",
		"teamId = {:t} && outlineCollectionId = {:c} && documentId = {:d}",
		dbx.Params{"t": p.TeamID, "c": p.CollectionID, "d": p.DocumentID},
		func(rec *core.Record) error {
			if p.Index == "" && index != nil {
				var err error
				if p.Index, err = index(); err != nil {
					return err
				}
			}
			fromPin(rec, &p)
			return nil
		})
	if err != nil {
		return nil, err
	}
	return ToPin(rec), nil
}

func (r *pinRepo) Update(ctx context.Context, p *Pin) error {
	rec, err := load(r.app, p.rec, "pins", p.ID)
	if err != nil {
		return err
	}
	fromPin(rec, p)
	if err := r.app.WithContext(ctx).Save(rec); err != nil {
		return err
	}
	*p = *ToPin(rec)
	return nil
}

func (r *pinRepo) Delete(ctx context.Context, p *Pin) error {
	rec, err := load(r.app, p.rec, "pins", p.ID)
	if err != nil {
		return err
	}
	return r.app.WithContext(ctx).Delete(rec)
}

// ToPin reads a pin from its record.
func ToPin(rec *core.Record) *Pin {
	return &Pin{
		ID:           rec.Id,
		DocumentID:   rec.GetString("documentId"),
		CollectionID: rec.GetString("outlineCollectionId"),
		TeamID:       rec.GetString("teamId"),
		CreatedByID:  rec.GetString("createdById"),
		Index:        rec.GetString("index"),
		CreatedAt:    rec.GetDateTime("createdAt").Time(),
		UpdatedAt:    rec.GetDateTime("updatedAt").Time(),
		rec:          rec,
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
	n, err := (&pinRepo{app: e.App}).Count(e.App.Context(),
		e.Record.GetString("teamId"), e.Record.GetString("outlineCollectionId"))
	if err != nil {
		return err
	}
	if n >= PinMax {
		return ErrPinLimit
	}
	return e.Next()
}

// teamPin reads a pin of the actor's team, a stand-in for the pin policies.
func (s *Store) teamPin(ctx context.Context, id string) (*Pin, error) {
	actor, _ := reqctx.ActorFrom(ctx)
	pin, err := s.Pins().Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if pin.TeamID != actor.TeamID {
		return nil, ErrForbidden
	}
	return pin, nil
}
