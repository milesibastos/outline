package service

import (
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/records"
)

// FindDocument is Document.findByPk(id, { userId }) for endpoint groups
// outside internal/documents: the document by uuid or urlId with the
// actor's memberships loaded, or nil when it does not exist, is deleted or
// is a template (findByPk looks for template: false). Callers authorize
// the result, and a nil document is the authorization error Outline gives
// unless the route uses rejectOnEmpty.
func FindDocument(r *Request, app core.App, id string) (*policy.Document, error) {
	rec, err := records.FindByPk(app, "documents", id, false)
	if err != nil || rec == nil || rec.GetBool("template") {
		return nil, err
	}
	return policy.LoadDocument(app, r.Actor, rec)
}

// AuthorizeDocument is FindDocument followed by authorize(user, action,
// document): a missing document is an authorization error.
func AuthorizeDocument(r *Request, app core.App, id, action string) (*policy.Document, error) {
	d, err := FindDocument(r, app, id)
	if err != nil {
		return nil, err
	}
	if d == nil || !policy.CanDocument(r.Actor, action, d) {
		return nil, api.AuthorizationError()
	}
	return d, nil
}
