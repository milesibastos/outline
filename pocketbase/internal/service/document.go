package service

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/records"
)

// FindDocument is Document.findByPk(id, { userId }) for endpoint groups
// outside internal/documents: the document by uuid or urlId with the
// actor's memberships loaded, or nil when it does not exist, is deleted or
// is a template (findByPk looks for template: false).
func FindDocument(app core.App, actor *policy.Actor, id string) (*policy.Document, error) {
	rec, err := records.FindByPk(app, "documents", id, false)
	if err != nil || rec == nil || rec.GetBool("template") {
		return nil, err
	}
	return policy.LoadDocument(app, actor, rec)
}

// AuthorizeDocument is FindDocument followed by authorize(user, action,
// document). A missing document is the authorization error Outline gives
// a null document, or not found with rejectOnEmpty.
func AuthorizeDocument(app core.App, actor *policy.Actor, id, action string, rejectOnEmpty bool) (*policy.Document, error) {
	d, err := FindDocument(app, actor, id)
	switch {
	case err != nil:
		return nil, err
	case d == nil && rejectOnEmpty:
		return nil, api.NotFoundError()
	case d == nil || !policy.CanDocument(actor, action, d):
		return nil, api.AuthorizationError()
	}
	return d, nil
}
