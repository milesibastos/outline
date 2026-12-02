package shares

import (
	"database/sql"
	"errors"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// share is a share with the associations it is presented with: its
// collection and document with the actor's memberships (the
// withCollectionPermissions scope), its creator and its team.
type share struct {
	*policy.Share
	User, Team *core.Record
}

// findShare returns the share matching where, or nil.
func findShare(app core.App, where ...dbx.Expression) (*core.Record, error) {
	rec := &core.Record{}
	q := app.RecordQuery(sharesName).Limit(1)
	for _, w := range where {
		q.AndWhere(w)
	}
	err := q.OrderBy("createdAt ASC").One(rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

// findDocument is Document.findByPk: a live document that is not a
// template, drafts included, or nil.
func findDocument(app core.App, id string) (*core.Record, error) {
	rec, err := documents.Find(app, id, false)
	if err != nil || rec == nil || rec.GetBool("template") {
		return nil, err
	}
	return rec, nil
}

// load loads the associations of share records for the actor, with no
// memberships when there is none. A deleted collection or document is left
// out, as by the paranoid includes.
func load(app core.App, actor *policy.Actor, recs ...*core.Record) ([]*share, error) {
	out := make([]*share, len(recs))
	for i, rec := range recs {
		s := &share{Share: &policy.Share{Record: rec}}
		if id := rec.GetString("outlineCollectionId"); id != "" {
			c, err := collections.Find(app, id, false)
			if err != nil {
				return nil, err
			}
			switch {
			case c == nil:
			case actor == nil:
				s.Collection = &policy.Collection{Record: c}
			default:
				if s.Collection, err = policy.LoadCollection(app, actor, c); err != nil {
					return nil, err
				}
			}
		}
		if id := rec.GetString("documentId"); id != "" {
			d, err := findDocument(app, id)
			if err != nil {
				return nil, err
			}
			switch {
			case d == nil:
			case actor == nil:
				s.Document = &policy.Document{Record: d}
			default:
				if s.Document, err = policy.LoadDocument(app, actor, d); err != nil {
					return nil, err
				}
			}
		}
		// Deleted creators are still shown (paranoid: false).
		if id := rec.GetString("userId"); id != "" {
			s.User, _ = app.FindRecordById("users", id)
		}
		var err error
		if s.Team, err = app.FindRecordById("teams", rec.GetString("teamId")); err != nil {
			return nil, err
		}
		out[i] = s
	}
	return out, nil
}

// loadOne is load for one share.
func loadOne(app core.App, actor *policy.Actor, rec *core.Record) (*share, error) {
	out, err := load(app, actor, rec)
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// findByID is Share.scope(withCollectionPermissions).findByPk(id): nil when
// there is no such share.
func findByID(app core.App, actor *policy.Actor, id string) (*share, error) {
	rec, err := findShare(app, dbx.HashExp{"id": id})
	if err != nil || rec == nil {
		return nil, err
	}
	return loadOne(app, actor, rec)
}

// present is presentShare.
func (h *handlers) present(s *share, opts present.ShareOptions) map[string]any {
	m := present.ShareModels{
		Share: s.Record,
		User:  s.User,
		URL:   auth.ShareURL(h.deps.Auth, s.Team, s.Record),
	}
	if s.Collection != nil {
		m.Collection = s.Collection.Record
	}
	if s.Document != nil {
		m.Document = s.Document.Record
	}
	return present.Share(m, opts)
}

// respond answers with one share and its policy.
func (h *handlers) respond(r *service.Request, s *share, opts present.ShareOptions) error {
	return api.OK(r.E, map[string]any{
		"data":     h.present(s, opts),
		"policies": policies(r, s.Share),
	})
}

// authorize is authorize(user, action, share), where a missing share is
// refused.
func authorize(r *service.Request, action string, s *share) error {
	if s == nil || !policy.CanShare(r.Actor, action, s.Share) {
		return api.AuthorizationError()
	}
	return nil
}
