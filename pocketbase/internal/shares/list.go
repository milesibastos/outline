package shares

import (
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// sortAttributes are the Share model's attributes, which shares.list sorts
// by, in the order Sequelize lists them.
var sortAttributes = []string{
	"id", "createdAt", "updatedAt", "published", "includeChildDocuments",
	"revokedAt", "lastAccessedAt", "expiresAt", "views", "urlId", "domain",
	"allowIndexing", "allowSubscriptions", "showLastUpdated", "showTOC",
	"title", "iconUrl", "revokedById", "userId", "teamId", "collectionId",
	"documentId",
}

// likeEscaper escapes LIKE's wildcards for ESCAPE '\'.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// --- shares.list -----------------------------------------------------------

// list answers the published, live shares of the collections and documents
// the actor can read: their own, or every member's for admins. Admins also
// see the shares of other people's drafts outside a collection.
func (h *handlers) list(r *service.Request, b api.Body) error {
	query, err := b.String("query")
	if err != nil {
		return err
	}
	sort, ok, err := b.OneOf("sort", sortAttributes...)
	if err != nil {
		return err
	}
	if !ok {
		sort = "updatedAt"
	}
	if sort == "collectionId" {
		sort = "outlineCollectionId"
	}
	direction, err := b.String("direction")
	if err != nil {
		return err
	}
	if direction != "ASC" {
		direction = "DESC"
	}
	p, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	if !r.Actor.CanTeam("listShares", h.deps.Auth.CloudHosted) {
		return api.AuthorizationError()
	}

	a := r.Actor
	documentJoin := dbx.And(dbx.HashExp{"documents.deletedAt": ""}, policy.AccessibleDocuments(a, false))
	if a.IsAdmin() {
		documentJoin = dbx.And(dbx.HashExp{"documents.deletedAt": ""}, dbx.Or(
			policy.AccessibleDocuments(a, false),
			dbx.HashExp{"documents.outlineCollectionId": ""},
		))
	}
	where := dbx.HashExp{"shares.teamId": a.TeamID(), "shares.published": true, "shares.revokedAt": ""}
	if !a.IsAdmin() {
		where["shares.userId"] = a.ID()
	}
	inCollection := dbx.Expression(dbx.HashExp{"collections.teamId": a.TeamID()})
	inDocument := dbx.Expression(dbx.HashExp{"documents.teamId": a.TeamID()})
	if query != "" {
		params := dbx.Params{"query": "%" + likeEscaper.Replace(query) + "%"}
		inCollection = dbx.And(inCollection, dbx.NewExp(`[[collections.name]] LIKE {:query} ESCAPE '\'`, params))
		inDocument = dbx.And(inDocument, dbx.NewExp(`[[documents.title]] LIKE {:query} ESCAPE '\'`, params))
	}
	base := func() *dbx.SelectQuery {
		return r.E.App.RecordQuery(sharesName).
			LeftJoin("collections", dbx.And(
				dbx.NewExp("[[collections.id]] = [[shares.outlineCollectionId]]"),
				policy.AccessibleCollections(a, false),
			)).
			LeftJoin("documents", dbx.And(dbx.NewExp("[[documents.id]] = [[shares.documentId]]"), documentJoin)).
			InnerJoin("teams", dbx.NewExp("[[teams.id]] = [[shares.teamId]] AND [[teams.deletedAt]] = ''")).
			AndWhere(where).
			AndWhere(dbx.Or(inCollection, inDocument))
	}

	var total int
	if err := base().Select("COUNT(*)").Row(&total); err != nil {
		return err
	}
	var recs []*core.Record
	err = base().Select("shares.*").
		OrderBy("shares." + sort + " " + direction).
		Offset(int64(p.Offset)).Limit(int64(p.Limit)).
		All(&recs)
	if err != nil {
		return err
	}
	shares, err := load(r.E.App, a, recs...)
	if err != nil {
		return err
	}
	data := make([]map[string]any, len(shares))
	ps := make([]*policy.Share, len(shares))
	for i, s := range shares {
		data[i] = h.present(s, present.ShareOptions{IsAdmin: a.IsAdmin()})
		ps[i] = s.Share
	}
	return api.OK(r.E, map[string]any{
		"pagination": p.Page(total),
		"data":       data,
		"policies":   policies(r, ps...),
	})
}
