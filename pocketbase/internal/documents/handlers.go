package documents

import (
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Register binds the documents.* endpoints. deps must already have its
// defaults applied (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps) {
	h := &handlers{deps: deps}
	perMinute := func(n int) *service.Limit { return &service.Limit{Requests: n, Window: time.Minute} }
	routes := []service.Route{
		{Name: "documents.list", Fn: h.list, Limit: perMinute(100)},
		{Name: "documents.archived", Fn: h.archived, Role: policy.RoleMember},
		{Name: "documents.deleted", Fn: h.deleted, Role: policy.RoleMember},
		{Name: "documents.viewed", Fn: h.viewed},
		{Name: "documents.drafts", Fn: h.drafts},
		{Name: "documents.info", Fn: h.info},
		{Name: "documents.insights", Fn: h.insights},
		{Name: "documents.users", Fn: h.users},
		{Name: "documents.documents", Fn: h.documents},
		{Name: "documents.memberships", Fn: h.memberships},
		{Name: "documents.group_memberships", Fn: h.groupMemberships},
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
	page, ms, err := pageMemberships(r, b, "user_permissions", "userId", "users")
	if err != nil {
		return err
	}
	userIDs := make([]string, len(ms))
	for i, m := range ms {
		userIDs[i] = m.GetString("userId")
	}
	users, err := present.ByID(r.E.App, "users", userIDs)
	if err != nil {
		return err
	}
	memberships := make([]any, len(ms))
	presentedUsers := make([]any, len(ms))
	for i, m := range ms {
		memberships[i] = present.Membership(m)
		presentedUsers[i] = present.User(users[m.GetString("userId")])
	}
	return api.OK(r.E, map[string]any{
		"pagination": page,
		"data":       map[string]any{"memberships": memberships, "users": presentedUsers},
	})
}

func (h *handlers) groupMemberships(r *service.Request, b api.Body) error {
	page, ms, err := pageMemberships(r, b, "group_permissions", "groupId", "groups")
	if err != nil {
		return err
	}
	groupIDs := make([]string, len(ms))
	for i, m := range ms {
		groupIDs[i] = m.GetString("groupId")
	}
	byID, err := present.ByID(r.E.App, "groups", groupIDs)
	if err != nil {
		return err
	}
	memberships := make([]any, len(ms))
	groupRecs := make([]*core.Record, len(ms))
	for i, m := range ms {
		memberships[i] = present.GroupMembership(m)
		groupRecs[i] = byID[m.GetString("groupId")]
	}
	groups, err := present.Groups(r.E.App, groupRecs)
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"pagination": page,
		"data":       map[string]any{"groupMemberships": memberships, "groups": groups},
	})
}

// pageMemberships reads a page of the document's memberships in table,
// newest first, filtered by permission and by the member's name (query).
// key is the member's column and members its table; deleted members are
// left out. The actor must be able to update the document.
func pageMemberships(r *service.Request, b api.Body, table, key, members string) (map[string]any, []*core.Record, error) {
	id, err := b.ID("id")
	if err != nil {
		return nil, nil, err
	}
	query, err := b.String("query")
	if err != nil {
		return nil, nil, err
	}
	permission, _, err := b.OneOf("permission", policy.Permissions...)
	if err != nil {
		return nil, nil, err
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return nil, nil, err
	}
	d, err := load(r, id, "update")
	if err != nil {
		return nil, nil, err
	}

	app := r.E.App
	where := func(q *dbx.SelectQuery) *dbx.SelectQuery {
		q = q.InnerJoin(members+" member", dbx.NewExp("member.id = [["+table+"."+key+"]] AND member.deletedAt = ''")).
			AndWhere(dbx.HashExp{table + ".documentId": d.Id})
		if permission != "" {
			q = q.AndWhere(dbx.HashExp{table + ".permission": permission})
		}
		if query != "" {
			q = q.AndWhere(dbx.Like("member.name", query))
		}
		return q
	}
	ms, pagination, err := api.PageQuery(r.E, page, func(offset, limit int) ([]*core.Record, error) {
		var ms []*core.Record
		err := where(app.RecordQuery(table)).OrderBy("[[" + table + ".createdAt]] DESC").
			Offset(int64(offset)).Limit(int64(limit)).All(&ms)
		return ms, err
	}, func() (int, error) {
		var total int
		err := where(app.DB().Select("count(*)").From(table)).Row(&total)
		return total, err
	})
	return pagination, ms, err
}
