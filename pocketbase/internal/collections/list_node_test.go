package collections_test

import (
	"net/http"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// TestNodeList ports describe("#collections.list") of
// server/routes/api/collections/collections.test.ts.
func TestNodeList(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	post := func(t *testing.T, c *testutil.Client, body map[string]any) testutil.Response {
		t.Helper()
		return c.Post("/api/collections.list", body).Expect(t, http.StatusOK)
	}
	archivedFilter := map[string]any{"statusFilter": []string{"archived"}}
	archivedAtFilter := map[string]any{"filters": []any{map[string]any{"field": "archivedAt", "operator": "isNotNull"}}}

	t.Run("should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.list")
	})

	t.Run("should return collections", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, nil)
		res := post(t, e.as(t, user), nil)
		expectListed(t, res, c.Id)
		expectPolicies(t, res, 1, "read")
	})

	t.Run("should include archived collections", func(t *testing.T) {
		team := e.team(t, nil)
		admin := e.user(t, team, "admin")
		c := e.collection(t, team, nil, archived(nil))
		data := post(t, e.as(t, admin), archivedFilter).List()
		if len(data) != 1 || !truthy(data[0]["archivedAt"]) || archivedByID(data[0]) != c.GetString("archivedById") {
			t.Fatalf("listed %v", data)
		}
	})

	t.Run("should include archived private collections for admin", func(t *testing.T) {
		team := e.team(t, nil)
		admin := e.user(t, team, "admin")
		c := e.collection(t, team, nil, archived(map[string]any{"permission": ""}))
		res := post(t, e.as(t, admin), archivedFilter)
		expectListed(t, res, c.Id)
		expectPolicies(t, res, 1, "restore")
	})

	t.Run("should not include archived private collections for member", func(t *testing.T) {
		team := e.team(t, nil)
		user := e.user(t, team, "member")
		e.collection(t, team, nil, archived(map[string]any{"permission": ""}))
		expectListed(t, post(t, e.as(t, user), archivedFilter))
	})

	t.Run("should exclude archived collections", func(t *testing.T) {
		team := e.team(t, nil)
		admin := e.user(t, team, "admin")
		e.collection(t, team, nil, archived(nil))
		expectListed(t, post(t, e.as(t, admin), nil))
	})

	t.Run("should not return private collections actor is not a member of", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, nil)
		e.collection(t, e.teamOf(t, user), nil, map[string]any{"permission": ""})
		expectListed(t, post(t, e.as(t, user), nil), c.Id)
	})

	t.Run("should return private collections actor is a member of", func(t *testing.T) {
		user := e.user(t, nil, "member")
		e.collection(t, nil, user, map[string]any{"permission": ""})
		e.collection(t, nil, user, map[string]any{"permission": ""})
		res := post(t, e.as(t, user), nil)
		expectPolicies(t, res, 2, "read")
	})

	t.Run("should return private collections actor is a group-member of", func(t *testing.T) {
		user := e.user(t, nil, "member")
		team := e.teamOf(t, user)
		e.collection(t, team, user, map[string]any{"permission": ""})
		c := e.collection(t, team, nil, map[string]any{"permission": ""})
		e.addGroup(t, c, e.group(t, team, "", user), "read")
		res := post(t, e.as(t, user), nil)
		expectPolicies(t, res, 2, "read")
	})

	t.Run("should not include archived collections", func(t *testing.T) {
		user := e.user(t, nil, "member")
		e.collection(t, nil, user, archived(nil))
		expectListed(t, post(t, e.as(t, user), nil))
	})

	t.Run("should not include a collection after it is archived", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, nil)
		client := e.as(t, user)
		expectListed(t, post(t, client, nil), c.Id)
		client.Post("/api/collections.archive", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)
		expectListed(t, post(t, client, nil))
	})

	t.Run("should filter by name ignoring case", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, map[string]any{"name": "Product Design"})
		e.collection(t, nil, user, map[string]any{"name": "Something else"})
		res := post(t, e.as(t, user), map[string]any{"filters": []any{map[string]any{"field": "name", "operator": "contains", "value": "DUCT DES"}}})
		expectListed(t, res, c.Id)
		if total := res.JSON["pagination"].(map[string]any)["total"]; total != float64(1) {
			t.Fatalf("total = %v", total)
		}
	})

	t.Run("should filter by name with the deprecated query param", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, map[string]any{"name": "Product Design"})
		e.collection(t, nil, user, map[string]any{"name": "Something else"})
		expectListed(t, post(t, e.as(t, user), map[string]any{"query": "duct des"}), c.Id)
	})

	t.Run("should treat wildcards in a name filter literally", func(t *testing.T) {
		user := e.user(t, nil, "member")
		e.collection(t, nil, user, map[string]any{"name": "Engineering"})
		res := post(t, e.as(t, user), map[string]any{"filters": []any{map[string]any{"field": "name", "operator": "contains", "value": "%"}}})
		expectListed(t, res)
	})

	t.Run("should exclude archived collections unless the filter targets archivedAt", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, map[string]any{"name": "Engineering"})
		e.collection(t, nil, user, archived(map[string]any{"name": "Engineering archive"}))
		res := post(t, e.as(t, user), map[string]any{"filters": []any{map[string]any{"field": "name", "operator": "startsWith", "value": "Engineering"}}})
		expectListed(t, res, c.Id)
	})

	t.Run("should include archived collections when filtering on archivedAt", func(t *testing.T) {
		team := e.team(t, nil)
		admin := e.user(t, team, "admin")
		c := e.collection(t, team, nil, archived(nil))
		e.collection(t, team, admin, nil)
		data := post(t, e.as(t, admin), archivedAtFilter).List()
		if len(data) != 1 || data[0]["id"] != c.Id || archivedByID(data[0]) != c.GetString("archivedById") {
			t.Fatalf("listed %v", data)
		}
	})

	t.Run("should combine a name filter with an archivedAt filter", func(t *testing.T) {
		team := e.team(t, nil)
		admin := e.user(t, team, "admin")
		c := e.collection(t, team, admin, archived(map[string]any{"name": "Engineering"}))
		e.collection(t, team, admin, map[string]any{"name": "Engineering"})
		res := post(t, e.as(t, admin), map[string]any{"filters": []any{
			map[string]any{"field": "archivedAt", "operator": "isNotNull"},
			map[string]any{"field": "name", "operator": "contains", "value": "engineer"},
		}})
		expectListed(t, res, c.Id)
	})

	t.Run("should include archived private collections for admin when filtering on archivedAt", func(t *testing.T) {
		team := e.team(t, nil)
		admin := e.user(t, team, "admin")
		c := e.collection(t, team, nil, archived(map[string]any{"permission": ""}))
		res := post(t, e.as(t, admin), archivedAtFilter)
		expectListed(t, res, c.Id)
		expectPolicies(t, res, 1, "restore")
	})

	t.Run("should include private collections for admin whenever the filter targets archivedAt", func(t *testing.T) {
		team := e.team(t, nil)
		admin := e.user(t, team, "admin")
		e.collection(t, team, nil, archived(map[string]any{"permission": ""}))
		e.collection(t, team, nil, map[string]any{"permission": ""})
		res := post(t, e.as(t, admin), map[string]any{"filters": []any{map[string]any{"operator": "OR", "filters": []any{
			map[string]any{"field": "archivedAt", "operator": "isNotNull"},
			map[string]any{"field": "archivedAt", "operator": "isNull"},
		}}}})
		if got := res.List(); len(got) != 2 {
			t.Fatalf("listed %v", ids(got))
		}
	})

	t.Run("should not include archived private collections for member when filtering on archivedAt", func(t *testing.T) {
		team := e.team(t, nil)
		user := e.user(t, team, "member")
		e.collection(t, team, nil, archived(map[string]any{"permission": ""}))
		expectListed(t, post(t, e.as(t, user), archivedAtFilter))
	})

	t.Run("should filter by createdById", func(t *testing.T) {
		team := e.team(t, nil)
		user := e.user(t, team, "member")
		other := e.user(t, team, "member")
		c := e.collection(t, team, user, nil)
		e.collection(t, team, other, nil)
		res := post(t, e.as(t, user), map[string]any{"filters": []any{map[string]any{"field": "createdById", "operator": "eq", "value": user.Id}}})
		expectListed(t, res, c.Id)
	})

	t.Run("should filter private collections by permission", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, map[string]any{"permission": ""})
		e.collection(t, nil, user, map[string]any{"permission": "read_write"})
		res := post(t, e.as(t, user), map[string]any{"filters": []any{map[string]any{"field": "permission", "operator": "isNull"}}})
		expectListed(t, res, c.Id)
	})

	rejected := func(name string, bodies ...map[string]any) {
		t.Run(name, func(t *testing.T) {
			client := e.as(t, e.user(t, nil, "member"))
			for _, body := range bodies {
				client.Post("/api/collections.list", body).Expect(t, http.StatusBadRequest)
			}
		})
	}
	rejected("should not allow filtering on an unknown permission",
		map[string]any{"filters": []any{map[string]any{"field": "permission", "operator": "eq", "value": "manage"}}})
	rejected("should not allow filters combined with deprecated parameters",
		map[string]any{"query": "test", "filters": []any{map[string]any{"field": "name", "operator": "contains", "value": "test"}}},
		map[string]any{"statusFilter": []string{"archived"}, "filters": []any{map[string]any{"field": "archivedAt", "operator": "isNotNull"}}})
	rejected("should not allow filtering on an unknown field",
		map[string]any{"filters": []any{map[string]any{"field": "deletedAt", "operator": "isNotNull"}}})
	rejected("should not allow pattern matching on a non-text field",
		map[string]any{"filters": []any{map[string]any{"field": "createdById", "operator": "contains", "value": "abc"}}})

	// Postgres refuses the date when the query runs, after every other check.
	t.Run("reports an out-of-range date after the other checks", func(t *testing.T) {
		client := e.as(t, e.user(t, nil, "member"))
		far := []any{map[string]any{"field": "createdAt", "operator": "gte", "value": "-P999999999Y"}}
		client.Post("/api/collections.list", map[string]any{"query": "test", "filters": far}).
			ExpectError(t, http.StatusBadRequest, "filters cannot be combined with deprecated parameters query or statusFilter")
		client.Post("/api/collections.list", map[string]any{"limit": 500, "filters": far}).
			ExpectError(t, http.StatusBadRequest, "Pagination limit is too large (max 100)")
		client.Post("/api/collections.list", map[string]any{"filters": far}).
			ExpectError(t, http.StatusBadRequest, "Date value in request is out of range")
	})
}
