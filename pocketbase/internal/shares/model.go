package shares

import (
	"database/sql"
	"errors"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// share is a share with the associations it is presented with: its
// collection and document with the actor's memberships (the
// withCollectionPermissions scope), its creator and its team.
type share struct {
	*policy.Share
	User, Team *core.Record
}

// notExpired is the notExpired scope: shares without an expiry or whose
// expiry is still ahead.
func notExpired() dbx.Expression {
	return dbx.Or(dbx.HashExp{"expiresAt": ""}, dbx.NewExp("[[expiresAt]] > {:now}", dbx.Params{"now": types.NowDateTime().String()}))
}

// isExpired is Share.isExpired.
func isExpired(rec *core.Record) bool {
	at := rec.GetDateTime("expiresAt")
	return !at.IsZero() && !at.Time().After(types.NowDateTime().Time())
}

// findShare returns the oldest share matching where, or nil.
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
	rec, err := records.FindByPk(app, "documents", id, false)
	if err != nil || rec == nil || rec.GetBool("template") {
		return nil, err
	}
	return rec, nil
}

// load loads the associations of share records for the actor (nil for
// nobody, who has no memberships), a few queries for all of them. Deleted
// collections and documents, and templates, are left out, as by the
// paranoid includes; deleted creators are kept (paranoid: false).
func load(app core.App, actor *policy.Actor, recs ...*core.Record) ([]*share, error) {
	var colIDs, docIDs, userIDs, teamIDs []string
	for _, r := range recs {
		colIDs = append(colIDs, r.GetString("outlineCollectionId"))
		docIDs = append(docIDs, r.GetString("documentId"))
		userIDs = append(userIDs, r.GetString("userId"))
		if actor == nil || r.GetString("teamId") != actor.TeamID() {
			teamIDs = append(teamIDs, r.GetString("teamId"))
		}
	}
	live := func(collection string, ids []string, where dbx.Expression) ([]*core.Record, error) {
		var out []*core.Record
		if ids = list.NonzeroUniques(ids); len(ids) == 0 {
			return nil, nil
		}
		err := app.RecordQuery(collection).
			AndWhere(dbx.In("id", list.ToInterfaceSlice(ids)...)).
			AndWhere(where).
			All(&out)
		return out, err
	}
	colRecs, err := live("collections", colIDs, dbx.HashExp{"deletedAt": ""})
	if err != nil {
		return nil, err
	}
	docRecs, err := live("documents", docIDs, dbx.HashExp{"deletedAt": "", "template": false})
	if err != nil {
		return nil, err
	}
	cols, err := policy.LoadCollections(app, actor, colRecs)
	if err != nil {
		return nil, err
	}
	docs, err := policy.LoadDocuments(app, actor, docRecs, false)
	if err != nil {
		return nil, err
	}
	users, err := present.ByID(app, "users", userIDs)
	if err != nil {
		return nil, err
	}
	teams, err := present.ByID(app, "teams", teamIDs)
	if err != nil {
		return nil, err
	}
	if actor != nil {
		teams[actor.TeamID()] = actor.Team
	}
	colByID := make(map[string]*policy.Collection, len(cols))
	for _, c := range cols {
		colByID[c.Id] = c
	}
	docByID := make(map[string]*policy.Document, len(docs))
	for _, d := range docs {
		docByID[d.Id] = d
	}

	out := make([]*share, len(recs))
	for i, r := range recs {
		team := teams[r.GetString("teamId")]
		if team == nil {
			return nil, sql.ErrNoRows
		}
		out[i] = &share{
			Share: &policy.Share{
				Record:     r,
				Collection: colByID[r.GetString("outlineCollectionId")],
				Document:   docByID[r.GetString("documentId")],
			},
			User: users[r.GetString("userId")],
			Team: team,
		}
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

// save stores the share with an audit event. Its urlId is checked by the
// validate hook (validateURLID).
func save(r *service.Request, tx core.App, rec *core.Record) error {
	return tx.WithContext(r.Audited(reqctx.EventOptions{})).Save(rec)
}

// validateURLID is the shares_urlId_teamId_not_revoked_uk index as Outline
// reports it: a urlId is unique among the team's live shares.
func validateURLID(e *core.RecordEvent) error {
	rec := e.Record
	if urlID := rec.GetString("urlId"); urlID != "" && rec.GetString("revokedAt") == "" {
		taken, err := findShare(e.App,
			dbx.HashExp{"urlId": urlID, "teamId": rec.GetString("teamId"), "revokedAt": ""},
			dbx.Not(dbx.HashExp{"id": rec.Id}),
		)
		if err != nil {
			return err
		}
		if taken != nil {
			return api.ValidationError("urlId must be unique (urlId)")
		}
	}
	return e.Next()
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

// presentAll presents the shares with their policies.
func (h *handlers) presentAll(r *service.Request, shares []*share, opts present.ShareOptions) ([]map[string]any, []policy.Policy) {
	data := make([]map[string]any, len(shares))
	ps := make([]*policy.Share, len(shares))
	for i, s := range shares {
		data[i] = h.present(s, opts)
		ps[i] = s.Share
	}
	return data, policy.SharePolicies(r.Actor, ps)
}

// respond answers with one share and its policy.
func (h *handlers) respond(r *service.Request, s *share, opts present.ShareOptions) error {
	data, policies := h.presentAll(r, []*share{s}, opts)
	return api.OK(r.E, map[string]any{"data": data[0], "policies": policies})
}

// authorize is authorize(user, action, share), where a missing share is
// refused.
func authorize(r *service.Request, action string, s *share) error {
	if s == nil || !policy.CanShare(r.Actor, action, s.Share) {
		return api.AuthorizationError()
	}
	return nil
}
