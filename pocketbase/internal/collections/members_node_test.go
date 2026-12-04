package collections_test

import (
	"net/http"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// TestNodeAddUser ports describe("#collections.add_user").
func TestNodeAddUser(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	users := func(t *testing.T, id string) int {
		return testutil.Count(t, e.app, "user_permissions", dbx.HashExp{"outlineCollectionId": id})
	}

	t.Run("should preserve existing permission when permission is omitted", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, nil, admin, map[string]any{"permission": ""})
		another := e.user(t, e.teamOf(t, admin), "member")
		m := e.addUser(t, c, another, "admin")
		e.as(t, admin).Post("/api/collections.add_user", map[string]any{"id": c.Id, "userId": another.Id}).Expect(t, http.StatusOK)
		if got := e.reload(t, m).GetString("permission"); got != "admin" {
			t.Fatalf("permission = %q", got)
		}
	})

	// Node creates a second membership for the creator, which onAfterCreate
	// already gave the manage permission, and counts it twice: user
	// memberships are unique per user here, so the members are counted.
	t.Run("should add user to collection with manage permission", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, map[string]any{"permission": ""})
		another := e.user(t, e.teamOf(t, user), "member")
		e.as(t, user).Post("/api/collections.add_user", map[string]any{"id": c.Id, "userId": another.Id}).Expect(t, http.StatusOK)
		if n := users(t, c.Id); n != 2 {
			t.Fatalf("expected 2 members, got %d", n)
		}
	})

	t.Run("should add user to collection", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, nil, admin, map[string]any{"permission": ""})
		another := e.user(t, e.teamOf(t, admin), "member")
		e.as(t, admin).Post("/api/collections.add_user", map[string]any{"id": c.Id, "userId": another.Id}).Expect(t, http.StatusOK)
		if n := users(t, c.Id); n != 2 {
			t.Fatalf("expected 2 members, got %d", n)
		}
	})

	// Not a Node case: the schema's permission is .optional(), so null is
	// refused as for collections.add_group.
	t.Run("should fail with status 400 bad request when permission is null", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, nil, admin, map[string]any{"permission": ""})
		another := e.user(t, e.teamOf(t, admin), "member")
		e.as(t, admin).Post("/api/collections.add_user", map[string]any{"id": c.Id, "userId": another.Id, "permission": nil}).
			ExpectError(t, http.StatusBadRequest, invalidPermission)
		if e.membership(t, c.Id, another) != nil {
			t.Fatal("expected no membership")
		}
	})

	t.Run("should not allow add self", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, e.teamOf(t, user), nil, map[string]any{"permission": ""})
		expectForbidden(t, e.as(t, user).Post("/api/collections.add_user", map[string]any{"id": c.Id, "userId": user.Id}))
	})

	t.Run("should require user in team", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, e.teamOf(t, user), nil, map[string]any{"permission": ""})
		another := e.user(t, nil, "member")
		expectForbidden(t, e.as(t, user).Post("/api/collections.add_user", map[string]any{"id": c.Id, "userId": another.Id}))
	})

	t.Run("should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.add_user")
	})

	t.Run("should require authorization", func(t *testing.T) {
		c := e.collection(t, nil, nil, nil)
		user := e.user(t, nil, "member")
		another := e.user(t, e.teamOf(t, user), "member")
		e.as(t, user).Post("/api/collections.add_user", map[string]any{"id": c.Id, "userId": another.Id}).Expect(t, http.StatusForbidden)
	})
}

// TestNodeAddGroup ports describe("#collections.add_group").
func TestNodeAddGroup(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	t.Run("should preserve existing permission when permission is omitted", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, nil, admin, map[string]any{"permission": ""})
		g := e.group(t, e.teamOf(t, admin), "")
		m := e.addGroup(t, c, g, "admin")
		e.as(t, admin).Post("/api/collections.add_group", map[string]any{"id": c.Id, "groupId": g.Id}).Expect(t, http.StatusOK)
		if got := e.reload(t, m).GetString("permission"); got != "admin" {
			t.Fatalf("permission = %q", got)
		}
	})

	t.Run("should add group to collection", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, nil, admin, map[string]any{"permission": ""})
		g := e.group(t, e.teamOf(t, admin), "")
		e.as(t, admin).Post("/api/collections.add_group", map[string]any{"id": c.Id, "groupId": g.Id}).Expect(t, http.StatusOK)
		if n := testutil.Count(t, e.app, "group_permissions", dbx.HashExp{"outlineCollectionId": c.Id}); n != 1 {
			t.Fatalf("expected 1 group, got %d", n)
		}
	})

	t.Run("should fail with status 400 bad request when permission is null", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, nil, admin, map[string]any{"permission": ""})
		g := e.group(t, e.teamOf(t, admin), "")
		e.as(t, admin).Post("/api/collections.add_group", map[string]any{"id": c.Id, "groupId": g.Id, "permission": nil}).
			ExpectError(t, http.StatusBadRequest, invalidPermission)
	})

	t.Run("should require group in team", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, map[string]any{"permission": ""})
		g := e.group(t, nil, "")
		expectForbidden(t, e.as(t, user).Post("/api/collections.add_group", map[string]any{"id": c.Id, "groupId": g.Id}))
	})

	t.Run("should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.add_group")
	})

	t.Run("should require authorization", func(t *testing.T) {
		c := e.collection(t, nil, nil, nil)
		user := e.user(t, nil, "member")
		g := e.group(t, e.teamOf(t, user), "")
		e.as(t, user).Post("/api/collections.add_group", map[string]any{"id": c.Id, "groupId": g.Id}).Expect(t, http.StatusForbidden)
	})
}

// TestNodeRemoveGroup ports describe("#collections.remove_group").
func TestNodeRemoveGroup(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	t.Run("should remove group from collection", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, nil, admin, map[string]any{"permission": ""})
		g := e.group(t, e.teamOf(t, admin), "")
		client := e.as(t, admin)
		client.Post("/api/collections.add_group", map[string]any{"id": c.Id, "groupId": g.Id}).Expect(t, http.StatusOK)
		groups := func() int {
			return testutil.Count(t, e.app, "group_permissions", dbx.HashExp{"outlineCollectionId": c.Id, "deletedAt": ""})
		}
		if n := groups(); n != 1 {
			t.Fatalf("expected 1 group, got %d", n)
		}
		client.Post("/api/collections.remove_group", map[string]any{"id": c.Id, "groupId": g.Id}).Expect(t, http.StatusOK)
		if n := groups(); n != 0 {
			t.Fatalf("expected no group, got %d", n)
		}
	})

	t.Run("should require group in team", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, e.teamOf(t, user), nil, map[string]any{"permission": ""})
		g := e.group(t, nil, "")
		expectForbidden(t, e.as(t, user).Post("/api/collections.remove_group", map[string]any{"id": c.Id, "groupId": g.Id}))
	})

	t.Run("should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.remove_group")
	})

	t.Run("should require authorization", func(t *testing.T) {
		c := e.collection(t, nil, nil, nil)
		user := e.user(t, nil, "member")
		g := e.group(t, e.teamOf(t, user), "")
		e.as(t, user).Post("/api/collections.remove_group", map[string]any{"id": c.Id, "groupId": g.Id}).Expect(t, http.StatusForbidden)
	})
}

// TestNodeRemoveUser ports describe("#collections.remove_user").
func TestNodeRemoveUser(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	t.Run("should remove user from collection", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, nil, admin, map[string]any{"permission": ""})
		another := e.user(t, e.teamOf(t, admin), "member")
		client := e.as(t, admin)
		client.Post("/api/collections.add_user", map[string]any{"id": c.Id, "userId": another.Id}).Expect(t, http.StatusOK)
		client.Post("/api/collections.remove_user", map[string]any{"id": c.Id, "userId": another.Id}).Expect(t, http.StatusOK)
		if n := testutil.Count(t, e.app, "user_permissions", dbx.HashExp{"outlineCollectionId": c.Id}); n != 1 {
			t.Fatalf("expected 1 member, got %d", n)
		}
	})

	t.Run("should fail with status 400 bad request if user is not a member", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, nil, admin, map[string]any{"permission": ""})
		nonMember := e.user(t, e.teamOf(t, admin), "member")
		e.as(t, admin).Post("/api/collections.remove_user", map[string]any{"id": c.Id, "userId": nonMember.Id}).
			ExpectError(t, http.StatusBadRequest, "User is not a collection member")
	})

	t.Run("should require user in team", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, e.teamOf(t, user), nil, map[string]any{"permission": ""})
		another := e.user(t, nil, "member")
		expectForbidden(t, e.as(t, user).Post("/api/collections.remove_user", map[string]any{"id": c.Id, "userId": another.Id}))
	})

	t.Run("should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.remove_user")
	})

	t.Run("should require authorization", func(t *testing.T) {
		c := e.collection(t, nil, nil, nil)
		user := e.user(t, nil, "member")
		another := e.user(t, e.teamOf(t, user), "member")
		e.as(t, user).Post("/api/collections.remove_user", map[string]any{"id": c.Id, "userId": another.Id}).Expect(t, http.StatusForbidden)
	})
}

// TestNodeGroupMemberships ports describe("#collections.group_memberships").
func TestNodeGroupMemberships(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	t.Run("should return groups in private collection", func(t *testing.T) {
		user := e.user(t, nil, "member")
		team := e.teamOf(t, user)
		g := e.group(t, team, "")
		c := e.collection(t, team, nil, map[string]any{"permission": ""})
		e.addUser(t, c, user, "read_write")
		m := e.addGroup(t, c, g, "read_write")
		data := e.as(t, user).Post("/api/collections.group_memberships", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data()
		groups, memberships := testutil.List(data["groups"]), testutil.List(data["groupMemberships"])
		if len(groups) != 1 || groups[0]["id"] != g.Id {
			t.Fatalf("groups %v", groups)
		}
		if len(memberships) != 1 || memberships[0]["id"] != m.Id || memberships[0]["permission"] != "read_write" {
			t.Fatalf("group memberships %v", memberships)
		}
	})

	t.Run("should allow filtering groups in collection by name", func(t *testing.T) {
		user := e.user(t, nil, "member")
		team := e.teamOf(t, user)
		g := e.group(t, team, "will find")
		c := e.collection(t, team, nil, map[string]any{"permission": ""})
		e.addUser(t, c, user, "read_write")
		e.addGroup(t, c, g, "read_write")
		e.addGroup(t, c, e.group(t, team, "wont find"), "read_write")
		data := e.as(t, user).Post("/api/collections.group_memberships", map[string]any{"id": c.Id, "query": "will"}).Expect(t, http.StatusOK).Data()
		if groups := testutil.List(data["groups"]); len(groups) != 1 || groups[0]["id"] != g.Id {
			t.Fatalf("groups %v", groups)
		}
	})

	t.Run("should allow filtering groups in collection by permission", func(t *testing.T) {
		user := e.user(t, nil, "member")
		team := e.teamOf(t, user)
		c := e.collection(t, team, nil, map[string]any{"permission": ""})
		e.addUser(t, c, user, "read_write")
		e.addGroup(t, c, e.group(t, team, ""), "read_write")
		g2 := e.group(t, team, "")
		e.addGroup(t, c, g2, "read")
		data := e.as(t, user).Post("/api/collections.group_memberships", map[string]any{"id": c.Id, "permission": "read"}).Expect(t, http.StatusOK).Data()
		if groups := testutil.List(data["groups"]); len(groups) != 1 || groups[0]["id"] != g2.Id {
			t.Fatalf("groups %v", groups)
		}
	})

	t.Run("should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.group_memberships")
	})

	t.Run("should require authorization", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, e.teamOf(t, user), nil, map[string]any{"permission": ""})
		e.as(t, user).Post("/api/collections.group_memberships", map[string]any{"id": c.Id}).Expect(t, http.StatusForbidden)
	})
}

// TestNodeMemberships ports describe("#collections.memberships").
func TestNodeMemberships(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	t.Run("should return members in private collection", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, map[string]any{"permission": ""})
		data := e.as(t, user).Post("/api/collections.memberships", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data()
		users, memberships := testutil.List(data["users"]), testutil.List(data["memberships"])
		if len(users) != 1 || users[0]["id"] != user.Id {
			t.Fatalf("users %v", users)
		}
		if len(memberships) != 1 || memberships[0]["id"] != e.membership(t, c.Id, user).Id || memberships[0]["permission"] != "admin" {
			t.Fatalf("memberships %v", memberships)
		}
	})

	t.Run("should allow filtering members in collection by name", func(t *testing.T) {
		user := e.user(t, nil, "member", map[string]any{"name": "Alice Smith"})
		c := e.collection(t, nil, user, nil)
		e.addUser(t, c, e.user(t, nil, "member", map[string]any{"name": "Won't find"}), "read_write")
		data := e.as(t, user).Post("/api/collections.memberships", map[string]any{"id": c.Id, "query": "Ali"}).Expect(t, http.StatusOK).Data()
		if users := testutil.List(data["users"]); len(users) != 1 || users[0]["id"] != user.Id {
			t.Fatalf("users %v", users)
		}
	})

	t.Run("should allow filtering members in collection by permission", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, nil)
		user2 := e.user(t, nil, "member")
		e.addUser(t, c, user2, "read")
		data := e.as(t, user).Post("/api/collections.memberships", map[string]any{"id": c.Id, "permission": "read"}).Expect(t, http.StatusOK).Data()
		if users := testutil.List(data["users"]); len(users) != 1 || users[0]["id"] != user2.Id {
			t.Fatalf("users %v", users)
		}
	})

	// Not a Node case: both memberships lists read permission as
	// .optional(), which refuses null.
	t.Run("should refuse a null permission filter", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, nil)
		client := e.as(t, user)
		for _, route := range []string{"collections.memberships", "collections.group_memberships"} {
			client.Post("/api/"+route, map[string]any{"id": c.Id, "permission": nil}).ExpectError(t, http.StatusBadRequest, invalidPermission)
		}
	})

	t.Run("should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.memberships")
	})

	t.Run("should require authorization", func(t *testing.T) {
		c := e.collection(t, nil, nil, nil)
		user := e.user(t, nil, "member")
		e.as(t, user).Post("/api/collections.memberships", map[string]any{"id": c.Id}).Expect(t, http.StatusForbidden)
	})
}
