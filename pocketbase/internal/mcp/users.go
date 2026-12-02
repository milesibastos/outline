package mcp

import (
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// This file ports server/mcp/tools/users.ts.

// pagination are the offset and limit fields of the list tools.
var pagination = []Field{
	{Name: "offset", Kind: Integer, Coerce: true, Optional: true, Min: Int(0), Description: "The pagination offset. Defaults to 0."},
	{Name: "limit", Kind: Integer, Coerce: true, Optional: true, Min: Int(1), Max: Int(100), Description: "The maximum number of results to return. Defaults to 25, max 100."},
}

// page reads the pagination fields, with their defaults.
func page(args Args) (offset, limit int) {
	return args.Int("offset", 0), args.Int("limit", 25)
}

// likeContains is QueryHelper.likeContains: a LIKE pattern matching s
// anywhere, with LIKE's wildcards escaped for ESCAPE '\'.
func likeContains(s string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s) + "%"
}

func userTools(c *call) []*Tool {
	if !c.can("users.list") {
		return nil
	}
	return []*Tool{{
		Name:        "list_users",
		Title:       "List users",
		Description: "Lists users in the workspace.",
		Annotations: ReadOnly,
		Input: append(Schema{
			{Name: "query", Kind: String, Optional: true, EmptyAsMissing: true, Description: "An optional search query to filter users by name or email."},
			{Name: "role", Kind: String, Optional: true, Enum: []string{policy.RoleAdmin, policy.RoleMember, policy.RoleViewer, policy.RoleGuest}, Description: "Filter users by role."},
			{Name: "filter", Kind: String, Optional: true, Enum: []string{"active", "suspended", "invited", "all"}, Description: "Filter users by status. Defaults to active, non-suspended users. Note filtering by 'suspended' is only available to admins."},
		}, pagination...),
		Run: c.listUsers,
	}}
}

func (c *call) listUsers(args Args) (*Result, error) {
	actor := c.Actor
	if !policy.CanListUsers(actor) {
		return nil, api.AuthorizationError()
	}
	conds := []dbx.Expression{dbx.HashExp{"teamId": actor.TeamID(), "deletedAt": ""}}
	suspended := dbx.HashExp{"suspendedAt": ""}

	// Non-admins never see suspended users.
	if !actor.IsAdmin() {
		conds = append(conds, suspended)
	}
	switch args.String("filter") {
	case "invited":
		conds = append(conds, dbx.HashExp{"lastActiveAt": ""})
	case "suspended":
		if actor.IsAdmin() {
			conds = append(conds, dbx.Not(suspended))
		}
	case "active":
		conds = append(conds, dbx.Not(dbx.HashExp{"lastActiveAt": ""}), suspended)
	case "all":
	default:
		conds = append(conds, suspended)
	}
	if role := args.String("role"); role != "" {
		conds = append(conds, dbx.HashExp{"role": role})
	}
	if query := args.String("query"); query != "" {
		// SQLite's LIKE ignores ASCII case only, and there is no unaccent.
		params := dbx.Params{"query": likeContains(query)}
		search := []dbx.Expression{dbx.NewExp(`[[name]] LIKE {:query} ESCAPE '\'`, params)}
		if policy.CanReadTeamEmails(actor) {
			search = append(search, dbx.NewExp(`[[email]] LIKE {:query} ESCAPE '\'`, params))
		}
		conds = append(conds, dbx.Or(search...))
	}

	offset, limit := page(args)
	var users []*core.Record
	err := c.E.App.RecordQuery("users").AndWhere(dbx.And(conds...)).
		OrderBy("name ASC").Offset(int64(offset)).Limit(int64(limit)).All(&users)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(users))
	for i, u := range users {
		out[i] = c.presentUser(u)
	}
	return SuccessList(out), nil
}

// presentUser is presentUser with the email and details the actor may read.
func (c *call) presentUser(u *core.Record) map[string]any {
	return present.UserWith(u, present.UserOptions{
		IncludeEmail:    policy.CanUser(c.Actor, "readEmail", u),
		IncludeDetails:  policy.CanUser(c.Actor, "readDetails", u),
		DefaultLanguage: c.defaultLanguage(),
	})
}

// defaultLanguage is DEFAULT_LANGUAGE.
func (c *call) defaultLanguage() string {
	if l := c.deps.Auth.DefaultLanguage; l != "" {
		return l
	}
	return "en_US"
}
