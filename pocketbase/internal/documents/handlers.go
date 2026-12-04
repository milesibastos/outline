package documents

import (
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Audited are the collections the documents.* endpoints write that no
// other group audits (see collections.Audited).
var Audited = []string{"shares"}

// Register binds the Document model's hooks and the documents.* endpoints.
// deps must already have its defaults applied (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps) {
	h := &handlers{deps: deps}
	bindHooks(app, deps)
	perMinute := func(n int) *service.Limit { return &service.Limit{Requests: n, Window: time.Minute} }
	perHour := func(n int) *service.Limit { return &service.Limit{Requests: n, Window: time.Hour} }
	routes := []service.Route{
		{Name: "documents.list", Fn: h.list, Limit: perMinute(100), Paginate: true},
		{Name: "documents.search", Fn: h.search, Limit: perMinute(100), Optional: true, Paginate: true},
		{Name: "documents.search_titles", Fn: h.searchTitles, Limit: perMinute(100), Paginate: true},
		{Name: "documents.archived", Fn: h.archived, Role: policy.RoleMember, Paginate: true},
		{Name: "documents.deleted", Fn: h.deleted, Role: policy.RoleMember, Paginate: true},
		{Name: "documents.viewed", Fn: h.viewed, Paginate: true},
		{Name: "documents.drafts", Fn: h.drafts, Paginate: true},
		{Name: "documents.info", Fn: h.info, Optional: true},
		{Name: "documents.insights", Fn: h.insights},
		{Name: "documents.users", Fn: h.users, Paginate: true},
		{Name: "documents.documents", Fn: h.documents},
		{Name: "documents.memberships", Fn: h.memberships, Paginate: true},
		{Name: "documents.group_memberships", Fn: h.groupMemberships, Paginate: true},
		{Name: "documents.archive", Fn: h.archive, Limit: perMinute(100)},
		{Name: "documents.delete", Fn: h.delete, Limit: perMinute(100)},
		{Name: "documents.unpublish", Fn: h.unpublish, Limit: perMinute(100)},
		{Name: "documents.restore", Fn: h.restore, Limit: perMinute(100), Role: policy.RoleMember},
		{Name: "documents.move", Fn: h.move, Limit: perMinute(100)},
		{Name: "documents.create", Fn: h.create, Limit: perMinute(25)},
		{Name: "documents.import", Fn: h.importDocument, Limit: perMinute(25), BodyLimit: deps.Files.ImportMaxSize + files.FormOverhead, Timeout: importRequestTimeout},
		{Name: "documents.update", Fn: h.update, Limit: perMinute(100)},
		{Name: "documents.add_user", Fn: h.addUser, Limit: perHour(100)},
		{Name: "documents.remove_user", Fn: h.removeUser, Limit: perHour(100)},
		{Name: "documents.add_group", Fn: h.addGroup, Limit: perHour(100)},
		{Name: "documents.remove_group", Fn: h.removeGroup, Limit: perHour(100)},
		{Name: "documents.export", Fn: h.export, Limit: perMinute(25)},
		{Name: "documents.duplicate", Fn: h.duplicate, Limit: perMinute(25)},
		{Name: "documents.templatize", Fn: h.templatize, Limit: perMinute(25), Role: policy.RoleMember},
		{Name: "templates.create", Fn: h.createTemplateHandler, Limit: perMinute(25)},
		{Name: "templates.list", Fn: h.listTemplates, Paginate: true},
		{Name: "templates.info", Fn: h.templateInfo},
		{Name: "templates.delete", Fn: h.deleteTemplate},
		{Name: "templates.restore", Fn: h.restoreTemplate},
		{Name: "templates.duplicate", Fn: h.duplicateTemplate},
		{Name: "templates.update", Fn: h.updateTemplate},
		{Name: "documents.empty_trash", Fn: h.emptyTrash, Limit: perHour(10), Role: policy.RoleAdmin},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

type handlers struct {
	deps service.Deps
}

// --- documents.memberships and group_memberships ---------------------------

func (h *handlers) memberships(r *service.Request, b api.Body) error {
	return listMemberships(r, b, collections.ListUserMemberships)
}

func (h *handlers) groupMemberships(r *service.Request, b api.Body) error {
	return listMemberships(r, b, collections.ListGroupMemberships)
}

// listMemberships answers a memberships endpoint for a document the actor
// can update, paged like paginateQuery.
func listMemberships(r *service.Request, b api.Body, list func(*service.Request, collections.MembershipQuery, dbx.HashExp, bool) error) error {
	q, err := collections.ReadMembershipQuery(r, b)
	if err != nil {
		return err
	}
	d, err := Load(r, r.E.App, q.ID, "update", false)
	if err != nil {
		return err
	}
	return list(r, q, dbx.HashExp{"documentId": d.Id}, true)
}
