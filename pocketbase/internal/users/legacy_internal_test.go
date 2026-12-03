package users

import (
	"encoding/json"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// TestLegacyUserParamsToFilter ports the legacyUserParamsToFilter cases of
// server/models/helpers/Filters.test.ts.
func TestLegacyUserParamsToFilter(t *testing.T) {
	type params struct {
		ids, emails  []string
		role, status string
		isAdmin      bool
	}
	for _, tc := range []struct {
		name string
		in   params
		want string
	}{
		{"returns undefined when no legacy params are set", params{isAdmin: true}, `null`},
		{"converts ids and emails to in leaves", params{ids: []string{"u1"}, emails: []string{"one@example.com"}},
			`{"operator":"AND","filters":[{"field":"id","operator":"in","value":["u1"]},{"field":"email","operator":"in","value":["one@example.com"]}]}`},
		{"converts role-style statuses to a role leaf", params{status: "viewers"},
			`{"field":"role","operator":"eq","value":"` + policy.RoleViewer + `"}`},
		{"gives an explicit role precedence over a role-style status", params{role: policy.RoleAdmin, status: "viewers"},
			`{"field":"role","operator":"eq","value":"` + policy.RoleAdmin + `"}`},
		{"converts the invited status to a lastActiveAt leaf", params{status: "invited"},
			`{"field":"lastActiveAt","operator":"isNull"}`},
		{"converts the active status to a pair of leaves", params{status: "active"},
			`{"operator":"AND","filters":[{"field":"lastActiveAt","operator":"isNotNull"},{"field":"suspendedAt","operator":"isNull"}]}`},
		{"converts the suspended status for admins only", params{status: "suspended", isAdmin: true},
			`{"field":"suspendedAt","operator":"isNotNull"}`},
		{"converts the suspended status for admins only (non-admin)", params{status: "suspended"}, `null`},
		{"applies no constraint for the all status", params{status: "all", isAdmin: true}, `null`},
		{"ANDs a role with a status", params{role: policy.RoleMember, status: "invited", isAdmin: true},
			`{"operator":"AND","filters":[{"field":"role","operator":"eq","value":"` + policy.RoleMember + `"},{"field":"lastActiveAt","operator":"isNull"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.in
			got, err := json.Marshal(legacyFilter(p.ids, p.emails, p.role, p.status, p.isAdmin))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}
