package users

import (
	"fmt"
	"net/mail"
	"slices"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/filter"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

var roles = []string{policy.RoleAdmin, policy.RoleMember, policy.RoleViewer, policy.RoleGuest}

// listFilters is UserFilterFields: the columns a users.list filter may
// reference.
var listFilters = filter.Schema{
	"id":           {Kind: filter.UUID, Operators: []string{"eq", "neq", "in", "notIn"}},
	"name":         {Kind: filter.String},
	"email":        {Kind: filter.String},
	"role":         {Kind: filter.String, Operators: []string{"eq", "neq", "in", "notIn"}, Values: roles},
	"createdAt":    {Kind: filter.Date},
	"updatedAt":    {Kind: filter.Date},
	"lastActiveAt": {Kind: filter.Date},
	"suspendedAt":  {Kind: filter.Date},
}

// statusFilters are UserStatusFilters, the deprecated "filter" values.
var statusFilters = []string{"invited", "viewers", "admins", "members", "active", "all", "suspended"}

// roleByStatus are the statuses that are shorthand for a role.
var roleByStatus = map[string]string{"viewers": policy.RoleViewer, "admins": policy.RoleAdmin, "members": policy.RoleMember}

// likeEscaper escapes LIKE's wildcards for ESCAPE '\'.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// legacyFilter is legacyUserParamsToFilter: the deprecated top-level
// parameters as one filter expression, or nil.
func legacyFilter(ids, emails []string, role, status string, isAdmin bool) *filter.Node {
	var leaves []filter.Node
	if len(ids) > 0 {
		leaves = append(leaves, filter.Condition("id", "in", ids))
	}
	if len(emails) > 0 {
		leaves = append(leaves, filter.Condition("email", "in", emails))
	}
	if role != "" {
		leaves = append(leaves, filter.Condition("role", "eq", role))
	}
	// An explicit role supersedes the role-style statuses.
	if status != "" && (role == "" || roleByStatus[status] == "") {
		if n := statusFilter(status, isAdmin); n != nil {
			leaves = append(leaves, *n)
		}
	}
	return filter.Combine(leaves)
}

// statusFilter is userStatusToFilter.
func statusFilter(status string, isAdmin bool) *filter.Node {
	if role := roleByStatus[status]; role != "" {
		n := filter.Condition("role", "eq", role)
		return &n
	}
	var n filter.Node
	switch status {
	case "invited":
		n = filter.Condition("lastActiveAt", "isNull", nil)
	case "active":
		n = filter.Group("AND", filter.Condition("lastActiveAt", "isNotNull", nil), filter.Condition("suspendedAt", "isNull", nil))
	case "suspended":
		// Suspended users are invisible to everyone but admins, for whom
		// the status is a no-op rather than an empty result.
		if !isAdmin {
			return nil
		}
		n = filter.Condition("suspendedAt", "isNotNull", nil)
	default:
		return nil
	}
	return &n
}

// listQuery is the validated body of users.list (UsersListSchema).
type listQuery struct {
	sort, direction, query, role, status string
	ids, emails                          []string
	filters                              []filter.Node
	filtersSet                           bool
}

func readListQuery(app core.App, b api.Body) (listQuery, error) {
	var q listQuery
	var err error
	direction, _ := b.String("direction")
	q.direction = "DESC"
	if direction == "ASC" {
		q.direction = "ASC"
	}
	if q.sort, err = b.String("sort"); err != nil {
		return q, err
	}
	if q.sort == "" {
		q.sort = "createdAt"
	} else {
		c, err := app.FindCachedCollectionByNameOrId(collectionName)
		if err != nil {
			return q, err
		}
		if c.Fields.GetByName(q.sort) == nil {
			return q, api.ValidationError("sort: Invalid sort parameter")
		}
	}
	if q.ids, _, err = api.Get[[]string](b, "ids"); err != nil {
		return q, err
	}
	for i, id := range q.ids {
		canonical, ok := urls.CanonicalUUID(id)
		if !ok {
			return q, api.ValidationError("ids.%d: Invalid UUID", i)
		}
		q.ids[i] = canonical
	}
	if q.emails, _, err = api.Get[[]string](b, "emails"); err != nil {
		return q, err
	}
	for i, email := range q.emails {
		if !validEmail(email) {
			return q, api.ValidationError("emails.%d: Invalid email address", i)
		}
		q.emails[i] = strings.ToLower(email)
	}
	if q.query, err = b.String("query"); err != nil {
		return q, err
	}
	if q.role, _, err = b.OneOf("role", roles...); err != nil {
		return q, err
	}
	if q.status, _, err = b.OneOf("filter", statusFilters...); err != nil {
		return q, err
	}
	if q.filtersSet = b.Has("filters"); q.filtersSet {
		if q.filters, err = filter.Parse(b["filters"], listFilters); err != nil {
			return q, err
		}
		if b.Has("ids") || b.Has("emails") || b.Has("role") || b.Has("filter") {
			return q, api.ValidationError("filters cannot be combined with deprecated parameters ids, emails, role, or filter")
		}
	}
	return q, nil
}

// validEmail is z.email(): a bare address.
func validEmail(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && strings.Contains(s[strings.LastIndex(s, "@"):], ".")
}

func (h *handlers) list(r *service.Request, b api.Body) error {
	q, err := readListQuery(r.E.App, b)
	if err != nil {
		return err
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	actor := r.Actor
	if !policy.CanListUsers(actor) {
		return api.AuthorizationError()
	}

	// The schema rejects callers that combine filters with the deprecated
	// parameters, so exactly one of these is set.
	where := filter.Combine(q.filters)
	if !q.filtersSet {
		where = legacyFilter(q.ids, q.emails, q.role, q.status, actor.IsAdmin())
	}

	conds := []dbx.Expression{dbx.HashExp{"teamId": actor.TeamID(), "deletedAt": ""}}

	// Suspended users are only ever visible to admins, and then only when
	// the request targets a status or references suspendedAt itself.
	if !actor.IsAdmin() || (q.status == "" && !filter.HasField(where, "suspendedAt")) {
		conds = append(conds, dbx.HashExp{"suspendedAt": ""})
	}

	// Filtering or sorting by email would reveal addresses the actor may not
	// see.
	canReadEmails := policy.CanReadTeamEmails(actor)
	if !canReadEmails && (q.sort == "email" || filter.HasField(where, "email")) {
		return api.AuthorizationError()
	}
	if where != nil {
		conds = append(conds, filter.Where(where, listFilters))
	}
	if q.query != "" {
		// SQLite's LIKE ignores ASCII case only, and there is no unaccent.
		params := dbx.Params{"query": "%" + likeEscaper.Replace(q.query) + "%"}
		search := []dbx.Expression{dbx.NewExp(`[[name]] LIKE {:query} ESCAPE '\'`, params)}
		if canReadEmails {
			search = append(search, dbx.NewExp(`[[email]] LIKE {:query} ESCAPE '\'`, params))
		}
		conds = append(conds, dbx.Or(search...))
	}

	app := r.E.App
	total, err := app.CountRecords(collectionName, conds...)
	if err != nil {
		return err
	}
	// Postgres sorts NULLs last ascending and first descending; PocketBase
	// stores them as "".
	var users []*core.Record
	err = app.RecordQuery(collectionName).AndWhere(dbx.And(conds...)).
		OrderBy(fmt.Sprintf("[[%s]] = '' %s", q.sort, q.direction), fmt.Sprintf("[[%s]] %s", q.sort, q.direction)).
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).All(&users)
	if err != nil {
		return err
	}

	// Only admins can see who invited a user.
	var inviters map[string]*core.Record
	if actor.IsAdmin() {
		ids := make([]string, 0, len(users))
		for _, u := range users {
			ids = append(ids, u.GetString("invitedById"))
		}
		if inviters, err = activeUsers(app, ids); err != nil {
			return err
		}
	}

	data := make([]map[string]any, len(users))
	for i, u := range users {
		data[i] = present.UserWith(u, present.UserOptions{
			IncludeEmail:    policy.CanUser(actor, "readEmail", u),
			IncludeDetails:  policy.CanUser(actor, "readDetails", u),
			DefaultLanguage: h.defaultLanguage(),
			InvitedBy:       inviters[u.GetString("invitedById")],
		})
	}
	return api.OK(r.E, map[string]any{
		"pagination": page.Page(int(total)),
		"data":       data,
		"policies":   policy.UserPolicies(actor, users),
	})
}

// activeUsers loads the users with the ids that are not deleted, by id.
func activeUsers(app core.App, ids []string) (map[string]*core.Record, error) {
	ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == "" })
	out := map[string]*core.Record{}
	if len(ids) == 0 {
		return out, nil
	}
	params := make([]any, len(ids))
	for i, id := range ids {
		params[i] = id
	}
	var recs []*core.Record
	err := app.RecordQuery(collectionName).AndWhere(dbx.In("id", params...)).AndWhere(dbx.HashExp{"deletedAt": ""}).All(&recs)
	for _, rec := range recs {
		out[rec.Id] = rec
	}
	return out, err
}
