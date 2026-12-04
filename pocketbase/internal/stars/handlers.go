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

	"ganigeorgiev.com/pocketbase/pocketbase/core"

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
		{Name: "stars.list", Fn: listStars, Paginate: true},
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

// readableDocuments is documents.FindAllByIDs in the order of ids.
func readableDocuments(r *service.Request, ids []string, includeDrafts bool) ([]*policy.Document, error) {
	docs, err := documents.FindAllByIDs(r, ids, includeDrafts)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*policy.Document, len(docs))
	for _, d := range docs {
		byID[d.Id] = d
	}
	ordered := make([]*policy.Document, 0, len(docs))
	for _, id := range ids {
		if d, ok := byID[id]; ok {
			ordered = append(ordered, d)
		}
	}
	return ordered, nil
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
