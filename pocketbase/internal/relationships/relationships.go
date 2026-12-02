// Package relationships ports Outline's relationships.* API endpoints
// (server/routes/api/relationships): the backlinks and similar-document
// links between documents.
package relationships

import (
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

const collection = "relationships"

// Types are the relationship types (RelationshipType).
var Types = []string{"backlink", "similar"}

// Register binds the relationships.* endpoints.
func Register(app core.App, deps service.Deps) {
	routes := []service.Route{
		{Name: "relationships.info", Fn: info},
		{Name: "relationships.list", Fn: listRelationships},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

// readable is Document.findByPk(id, { userId, rejectOnEmpty: true })
// followed by authorize(user, "read", document): a missing document is not
// found, one the actor cannot read an authorization error.
func readable(r *service.Request, id string) (*policy.Document, error) {
	d, err := service.FindDocument(r, r.E.App, id)
	switch {
	case err != nil:
		return nil, err
	case d == nil:
		return nil, api.NotFoundError()
	case !policy.CanDocument(r.Actor, "read", d):
		return nil, api.AuthorizationError()
	}
	return d, nil
}

func info(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	rel, err := r.E.App.FindRecordById(collection, id)
	if err != nil {
		return api.NotFoundError()
	}
	doc, err := readable(r, rel.GetString("documentId"))
	if err != nil {
		return err
	}
	reverse, err := readable(r, rel.GetString("reverseDocumentId"))
	if err != nil {
		return err
	}
	docs := []*policy.Document{doc, reverse}
	presented, err := r.Present.Documents(r.Ctx, docs, present.DocumentOptions{})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"data":     map[string]any{"relationship": present.Relationship(rel), "documents": presented},
		"policies": policy.DocumentPolicies(r.Actor, docs),
	})
}

// readDocumentID reads a ValidateDocumentId key, "" when it is not sent.
func readDocumentID(b api.Body, key string) (string, error) {
	if !b.Set(key) {
		return "", nil
	}
	id, err := b.ID(key)
	if err != nil {
		return "", api.ValidationError("%s: Must be uuid or url slug", key)
	}
	return id, nil
}

func listRelationships(r *service.Request, b api.Body) error {
	p, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	kind, _, err := b.OneOf("type", Types...)
	if err != nil {
		return err
	}
	documentID, err := readDocumentID(b, "documentId")
	if err != nil {
		return err
	}
	reverseDocumentID, err := readDocumentID(b, "reverseDocumentId")
	if err != nil {
		return err
	}
	if (documentID == "") == (reverseDocumentID == "") {
		return api.ValidationError("body: One of documentId or reverseDocumentId is required")
	}

	// Results are anchored to one document the actor can read; the
	// documents on the other side are filtered by access below.
	anchorKey, relatedKey, anchorID := "documentId", "reverseDocumentId", documentID
	if documentID == "" {
		anchorKey, relatedKey, anchorID = "reverseDocumentId", "documentId", reverseDocumentID
	}
	anchor, err := readable(r, anchorID)
	if err != nil {
		return err
	}
	where := dbx.HashExp{anchorKey: anchor.Id}
	if kind != "" {
		where["type"] = kind
	}
	var rels []*core.Record
	err = r.E.App.RecordQuery(collection).AndWhere(where).
		OrderBy("createdAt DESC").
		Offset(int64(p.Offset)).Limit(int64(p.Limit)).
		All(&rels)
	if err != nil {
		return err
	}

	// Document.findAllWithCtx({ includeDrafts: true }): the related
	// documents the actor can read.
	related := make([]string, len(rels))
	for i, rel := range rels {
		related[i] = rel.GetString(relatedKey)
	}
	var docs []*policy.Document
	if ids := list.NonzeroUniques(related); len(ids) > 0 {
		var recs []*core.Record
		err = r.E.App.RecordQuery("documents").
			AndWhere(dbx.In("documents.id", list.ToInterfaceSlice(ids)...)).
			AndWhere(dbx.HashExp{"documents.deletedAt": ""}).
			AndWhere(policy.AccessibleDocuments(r.Actor, false)).
			All(&recs)
		if err != nil {
			return err
		}
		if docs, err = policy.LoadDocuments(r.E.App, r.Actor, recs, false); err != nil {
			return err
		}
	}
	readableIDs := make(map[string]bool, len(docs))
	for _, d := range docs {
		readableIDs[d.Id] = true
	}

	data := []map[string]any{}
	policies := policy.DocumentPolicies(r.Actor, docs)
	for _, rel := range rels {
		if readableIDs[rel.GetString(relatedKey)] {
			data = append(data, present.Relationship(rel))
			// No policy covers relationships, so their abilities are empty.
			policies = append(policies, policy.Policy{ID: rel.Id, Abilities: map[string]policy.Ability{}})
		}
	}
	presented, err := r.Present.Documents(r.Ctx, docs, present.DocumentOptions{})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"pagination": p.Info(),
		"data":       map[string]any{"relationships": data, "documents": presented},
		"policies":   policies,
	})
}
