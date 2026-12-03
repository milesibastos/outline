// Package stars ports Outline's stars.* and pins.* API endpoints
// (server/routes/api/stars and pins). Reads and writes go through
// internal/repo, which owns the stars and pins hooks and audit events; this
// package adds the request validation, the policies and the responses.
//
// Each write authorizes and writes in one transaction, as the Node routes
// do with their transaction() middleware.
package stars

import (
	"regexp"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Register binds the stars.* and pins.* endpoints. The app needs
// repo.RegisterHooks.
func Register(app core.App, deps service.Deps) {
	perMinute25 := &service.Limit{Requests: 25, Window: time.Minute}
	routes := []service.Route{
		{Name: "stars.create", Fn: createStar, Limit: perMinute25},
		{Name: "stars.list", Fn: listStars},
		{Name: "stars.update", Fn: updateStar},
		{Name: "stars.delete", Fn: deleteStar},
		{Name: "pins.create", Fn: createPin, Limit: perMinute25},
		{Name: "pins.info", Fn: pinInfo},
		{Name: "pins.list", Fn: listPins},
		{Name: "pins.update", Fn: updatePin},
		{Name: "pins.delete", Fn: deletePin},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

// printableASCII is ValidateIndex.regex: a sidebar index is printable ASCII.
var printableASCII = regexp.MustCompile(`^[\x20-\x7E]+$`)

// readIndex reads an index key. It is "" when not sent, unless required.
func readIndex(b api.Body, required bool, message string) (string, error) {
	if !required && !b.Has("index") {
		return "", nil
	}
	index, err := b.Required("index")
	if err != nil {
		return "", err
	}
	if !printableASCII.MatchString(index) {
		return "", api.ValidationError("index: %s", message)
	}
	return index, nil
}

// readDocumentID reads a key that must be a uuid or a url slug
// (ValidateDocumentId), or "" when it is not sent. null is refused, as by
// zod's optional().
func readDocumentID(b api.Body, key, message string) (string, error) {
	if !b.Has(key) {
		return "", nil
	}
	id, err := b.ID(key)
	if err != nil {
		return "", api.ValidationError("%s: %s", key, message)
	}
	return id, nil
}

// findDocument is Document.findByPk with the actor's memberships: nil when
// the document does not exist, is deleted or is a template, which
// authorize() refuses.
func findDocument(r *service.Request, app core.App, id string) (*policy.Document, error) {
	rec, err := documents.Find(app, id, false)
	if err != nil || rec == nil || rec.GetBool("template") {
		return nil, err
	}
	return policy.LoadDocument(app, r.Actor, rec)
}

// authorizeDocument is authorize(user, action, document), where a missing
// document is refused.
func authorizeDocument(r *service.Request, action string, d *policy.Document) error {
	if d == nil || !policy.CanDocument(r.Actor, action, d) {
		return api.AuthorizationError()
	}
	return nil
}

var (
	// notTemplate leaves out templates, which are not Documents in Outline.
	notTemplate = dbx.NewExp("[[documents.template]] = 0")

	// published is the Document default scope: published documents, not
	// templates and not trial imports.
	published = dbx.And(
		dbx.NewExp("[[documents.publishedAt]] != ''"), notTemplate,
		dbx.NewExp("json_extract([[documents.sourceMetadata]], '$.trial') IS NULL"),
	)
)

// readableDocuments is Document.findAllWithCtx for the given ids: the live
// documents among them that the actor can read, drafts included only with
// includeDrafts and only the actor's own or ones they are a member of, in
// the order of ids.
func readableDocuments(r *service.Request, ids []string, includeDrafts bool) ([]*policy.Document, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	scope := published
	if includeDrafts {
		scope = dbx.And(notTemplate, policy.VisibleDrafts(r.Actor.ID()))
	}
	var recs []*core.Record
	err := r.E.App.RecordQuery("documents").AndWhere(dbx.And(
		dbx.In("documents.id", list.ToInterfaceSlice(ids)...),
		policy.AccessibleDocuments(r.Actor, false),
		scope,
		dbx.HashExp{"documents.deletedAt": ""},
	)).All(&recs)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*core.Record, len(recs))
	for _, rec := range recs {
		byID[rec.Id] = rec
	}
	ordered := make([]*core.Record, 0, len(recs))
	for _, id := range ids {
		if rec, ok := byID[id]; ok {
			ordered = append(ordered, rec)
		}
	}
	return policy.LoadDocuments(r.E.App, r.Actor, ordered, false)
}

// respondList answers a list endpoint: the models under key, the documents
// they point to, and the policies of both.
func respondList(r *service.Request, p api.Pagination, key string, items []map[string]any, docs []*policy.Document, policies []policy.Policy) error {
	data, err := r.Present.Documents(r.Ctx, docs, present.DocumentOptions{})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"pagination": p.Info(),
		"data":       map[string]any{key: items, "documents": data},
		"policies":   append(policy.DocumentPolicies(r.Actor, docs), policies...),
	})
}
