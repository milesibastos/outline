// Package accessrequests ports the accessRequests.* endpoints
// (server/routes/api/accessRequests): a member asks for access to a
// document they cannot read, and someone who manages the document's
// members approves it, which adds the member to the document, or
// dismisses it.
//
// A person has at most one pending request per document, which the
// AccessRequest model checks before creating one and the partial unique
// index access_requests_document_id_user_id_pending enforces.
package accessrequests

import (
	"database/sql"
	"errors"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// AccessRequestStatus.
const (
	statusPending   = "pending"
	statusApproved  = "approved"
	statusDismissed = "dismissed"
)

const collection = "access_requests"

// Register binds auditing for access requests and the endpoints. deps must
// already have its defaults applied (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps) {
	events.Register(app, deps.Events, collection)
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

// canDocument checks an action on a document for the actor.
func canDocument(r *service.Request, app core.App, d *core.Record, action string) (bool, error) {
	docs, err := policy.LoadDocuments(app, r.Actor, []*core.Record{d}, false)
	if err != nil {
		return false, err
	}
	return policy.CanDocument(r.Actor, action, docs[0]), nil
}

// requester returns the person who asked, or nil when the user is deleted:
// the AccessRequest default scope only finds requests of live users.
func requester(app core.App, request *core.Record) (*core.Record, error) {
	user, err := app.FindRecordById("users", request.GetString("userId"))
	if errors.Is(err, sql.ErrNoRows) || err == nil && !user.GetDateTime("deletedAt").IsZero() {
		return nil, nil
	}
	return user, err
}

// respond writes the request with its requester and responder.
func respond(r *service.Request, request *core.Record) error {
	user, err := requester(r.E.App, request)
	if err != nil {
		return err
	}
	var responder *core.Record
	if id := request.GetString("responderId"); id != "" {
		if responder, err = r.E.App.FindRecordById("users", id); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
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
	var request *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := findDocument(tx, documentID)
		if err != nil {
			return err
		}
		canRead, err := canDocument(r, tx, d, "read")
		if err != nil {
			return err
		}
		if canRead {
			return api.InvalidRequestError("User already has document access")
		}
		if d.GetString("teamId") != r.Actor.TeamID() {
			return api.NotFoundError()
		}
		pending, err := tx.CountRecords(collection, dbx.HashExp{"documentId": d.Id, "userId": r.Actor.ID(), "status": statusPending})
		if err != nil {
			return err
		}
		if pending > 0 {
			return api.ValidationError("A pending access request already exists for this document and user.")
		}
		if request, err = records.NewIn(tx, collection); err != nil {
			return err
		}
		request.Load(map[string]any{
			"documentId": d.Id,
			"teamId":     r.Actor.TeamID(),
			"userId":     r.Actor.ID(),
			"status":     statusPending,
		})
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), request)
	})
	if err != nil {
		return err
	}
	return respond(r, request)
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
	if id == "" && documentID == "" {
		return api.ValidationError("body: Either 'id' or 'documentId' must be provided")
	}

	var request *core.Record
	switch {
	case id != "":
		request, err = find(r.E.App, dbx.HashExp{"access_requests.id": id})
	default:
		d, findErr := documents.Find(r.E.App, documentID, false)
		if findErr != nil {
			return findErr
		}
		if d != nil {
			request, err = find(r.E.App, dbx.HashExp{
				"access_requests.documentId": d.Id, "access_requests.userId": r.Actor.ID(), "access_requests.status": statusPending,
			})
		}
	}
	if err != nil {
		return err
	}
	if request == nil {
		return &api.Error{Status: 404, ID: "not_found", Message: "Access request not found"}
	}
	if !r.Actor.CanAccessRequest("read", request) {
		return api.AuthorizationError()
	}
	return respond(r, request)
}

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
		if request.GetString("status") != statusPending {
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
		if request.GetString("status") != statusPending {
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
	var request *core.Record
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
		user, err := requester(tx, request)
		if err != nil {
			return err
		}
		if !canManage || user == nil || !r.Actor.CanReadUser(user) {
			return api.AuthorizationError()
		}
		return fn(tx, request)
	})
	if err != nil {
		return err
	}
	return respond(r, request)
}

// respondTo is AccessRequest.approve and dismiss: the actor answers.
func respondTo(r *service.Request, tx core.App, request *core.Record, status string) error {
	request.Load(map[string]any{
		"status":      status,
		"responderId": r.Actor.ID(),
		"respondedAt": types.NowDateTime(),
	})
	return tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), request)
}
