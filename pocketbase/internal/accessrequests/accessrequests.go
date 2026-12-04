// Package accessrequests ports the accessRequests.* endpoints
// (server/routes/api/accessRequests): a member asks for access to a
// document they cannot read, and someone who manages the document's
// members approves it, which adds the member to the document, or
// dismisses it.
//
// A person has at most one pending request per document, which a create
// hook checks as the AccessRequest model does, and the partial unique index
// access_requests_document_id_user_id_pending enforces.
package accessrequests

import (
	"database/sql"
	"errors"
	"net/http"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// AccessRequestStatus.
const (
	StatusPending   = "pending"
	statusApproved  = "approved"
	statusDismissed = "dismissed"
)

const collection = "access_requests"

// Register binds auditing for access requests and the endpoints. deps must
// already have its defaults applied (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps) {
	events.Register(app, deps.Events, collection)
	app.OnRecordCreate(collection).BindFunc(checkNoPendingRequest)
	limit := &service.Limit{Requests: 25, Window: time.Minute}
	routes := []service.Route{
		{Name: "accessRequests.create", Fn: create, Limit: limit},
		{Name: "accessRequests.info", Fn: info, Limit: limit},
		{Name: "accessRequests.approve", Fn: approve, Limit: limit},
		{Name: "accessRequests.dismiss", Fn: dismiss, Limit: limit},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

// findDocument is Document.findByPk with rejectOnEmpty: a missing or
// deleted document, or a template, is not found.
func findDocument(app core.App, id string) (*core.Record, error) {
	d, err := documents.Find(app, id, false)
	if err != nil {
		return nil, err
	}
	if d == nil || d.GetBool("template") {
		return nil, api.NotFoundError()
	}
	return d, nil
}

// checkNoPendingRequest is validateNoDuplicatePendingRequest.
func checkNoPendingRequest(e *core.RecordEvent) error {
	r := e.Record
	pending, err := e.App.CountRecords(collection, dbx.HashExp{
		"documentId": r.GetString("documentId"), "userId": r.GetString("userId"), "status": StatusPending,
	})
	if err != nil {
		return err
	}
	if pending > 0 {
		return api.ValidationError("A pending access request already exists for this document and user.")
	}
	return e.Next()
}

// canDocument checks an action on a document for the actor.
func canDocument(r *service.Request, app core.App, d *core.Record, action string) (bool, error) {
	doc, err := policy.LoadDocument(app, r.Actor, d)
	if err != nil {
		return false, err
	}
	return policy.CanDocument(r.Actor, action, doc), nil
}

// respond writes the request with its requester, user, and its responder,
// who is the actor when someone answered it in this request. A deleted
// responder is left out, as the paranoid User scope leaves it out of the
// AccessRequest default scope.
func respond(r *service.Request, request, user *core.Record) error {
	var responder *core.Record
	switch id := request.GetString("responderId"); id {
	case "":
	case r.Actor.ID():
		responder = r.Actor.User
	default:
		var err error
		if responder, err = r.E.App.FindRecordById("users", id); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if responder != nil && !responder.GetDateTime("deletedAt").IsZero() {
			responder = nil
		}
	}
	return api.OK(r.E, map[string]any{
		"data":     present.AccessRequest(request, user, responder),
		"policies": policy.AccessRequestPolicies(r.Actor, []*core.Record{request}),
	})
}

// create is accessRequests.create.
func create(r *service.Request, b api.Body) error {
	documentID, err := b.ID("documentId")
	if err != nil {
		return err
	}
	d, err := findDocument(r.E.App, documentID)
	if err != nil {
		return err
	}
	canRead, err := canDocument(r, r.E.App, d, "read")
	if err != nil {
		return err
	}
	if canRead {
		return api.InvalidRequestError("User already has document access")
	}
	if d.GetString("teamId") != r.Actor.TeamID() {
		return api.NotFoundError()
	}
	request, err := records.NewIn(r.E.App, collection)
	if err != nil {
		return err
	}
	request.Load(map[string]any{
		"documentId": d.Id,
		"teamId":     r.Actor.TeamID(),
		"userId":     r.Actor.ID(),
		"status":     StatusPending,
	})
	if err := r.E.App.WithContext(r.Audited(reqctx.EventOptions{})).Save(request); err != nil {
		return err
	}
	return respond(r, request, r.Actor.User)
}

// info is accessRequests.info, by id or by document for the actor's
// pending request.
func info(r *service.Request, b api.Body) error {
	id, err := b.OptionalUUID("id")
	if err != nil {
		return err
	}
	documentID, err := b.String("documentId")
	if err != nil {
		return err
	}

	// documentId is zodIdType().optional(): a uuid or a urlId slug when sent.
	if b.Set("documentId") {
		if u, s := urls.ParseID(documentID); u == "" && s == "" {
			return api.ValidationError("documentId: Must be a valid UUID or slug")
		}
	}
	if id == "" && documentID == "" {
		return api.ValidationError("body: Either 'id' or 'documentId' must be provided")
	}

	where := dbx.HashExp{"access_requests.id": id}
	if id == "" {
		d, err := documents.Find(r.E.App, documentID, false)
		if err != nil {
			return err
		}

		// Document.findByPk looks for template: false.
		if d == nil || d.GetBool("template") {
			return requestNotFound
		}
		where = dbx.HashExp{
			"access_requests.documentId": d.Id, "access_requests.userId": r.Actor.ID(), "access_requests.status": StatusPending,
		}
	}
	request, err := find(r.E.App, where)
	if err != nil {
		return err
	}
	if request == nil {
		return requestNotFound
	}
	if !r.Actor.CanAccessRequest(request) {
		return api.AuthorizationError()
	}
	user, err := r.E.App.FindRecordById("users", request.GetString("userId"))
	if err != nil {
		return err
	}
	return respond(r, request, user)
}

var requestNotFound = &api.Error{Status: http.StatusNotFound, ID: "not_found", Message: "Access request not found"}

// find returns the first request matching where whose requester is not
// deleted, or nil.
func find(app core.App, where dbx.Expression) (*core.Record, error) {
	request := &core.Record{}
	err := app.RecordQuery(collection).
		InnerJoin("users", dbx.NewExp("[[users.id]] = [[access_requests.userId]] AND [[users.deletedAt]] = ''")).
		AndWhere(where).Limit(1).One(request)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return request, err
}

// approve is accessRequests.approve: the requester becomes a member of the
// document with the permission, unless they already are one.
func approve(r *service.Request, b api.Body) error {
	permission, ok, err := b.OneOf("permission", policy.Permissions...)
	if err != nil {
		return err
	}
	if !ok {
		permission = policy.PermissionRead
	}
	return answer(r, b, func(tx core.App, request *core.Record) error {
		if request.GetString("status") != StatusPending {
			return api.InvalidRequestError("Access request has already been responded to")
		}
		scope := collections.DocumentScope(request.GetString("documentId"))
		m, err := collections.FindMembership(tx, collections.UserMember, scope, request.GetString("userId"))
		if err != nil {
			return err
		}
		if m == nil {
			if _, err := collections.SaveMembership(r.Ctx, tx, collections.UserMember, scope,
				request.GetString("userId"), permission, permission, r.Actor.ID(), nil); err != nil {
				return err
			}
		}
		return respondTo(r, tx, request, statusApproved)
	})
}

// dismiss is accessRequests.dismiss. A request already answered stays as
// it is.
func dismiss(r *service.Request, b api.Body) error {
	return answer(r, b, func(tx core.App, request *core.Record) error {
		if request.GetString("status") != StatusPending {
			return nil
		}
		return respondTo(r, tx, request, statusDismissed)
	})
}

// answer loads the request with the id in the body for someone who manages
// the document's members, runs fn in a transaction and writes the request.
func answer(r *service.Request, b api.Body, fn func(tx core.App, request *core.Record) error) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	var request, user *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if request, err = find(tx, dbx.HashExp{"access_requests.id": id}); err != nil {
			return err
		}
		if request == nil {
			return api.NotFoundError()
		}
		d, err := findDocument(tx, request.GetString("documentId"))
		if err != nil {
			return err
		}
		canManage, err := canDocument(r, tx, d, "manageUsers")
		if err != nil {
			return err
		}
		if !canManage {
			return api.AuthorizationError()
		}
		if user, err = collections.FindTeamUser(tx, r.Actor, request.GetString("userId")); err != nil {
			return err
		}
		return fn(tx, request)
	})
	if err != nil {
		return err
	}
	return respond(r, request, user)
}

// respondTo is AccessRequest.approve and dismiss: the actor answers.
func respondTo(r *service.Request, tx core.App, request *core.Record, status string) error {
	request.Load(map[string]any{
		"status":      status,
		"responderId": r.Actor.ID(),
		"respondedAt": types.NowDateTime(),
	})
	return tx.WithContext(r.Audited(reqctx.EventOptions{})).Save(request)
}
