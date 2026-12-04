package collections_test

// Ports server/models/UserMembership.test.ts and GroupMembership.test.ts.
// Subtests are named after the Node cases.

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// grantConcurrently saves two memberships of the same member and scope at
// once, with different permissions, each in its own transaction, as two
// requests would. PocketBase runs write transactions on one connection, so
// they never overlap: this checks that the second grant updates the first
// membership, not that SaveMembership locks. The Node case's uppercase ids
// have no counterpart, as api.Body.UUID canonicalizes ids before they get
// here.
func grantConcurrently(t *testing.T, app core.App, k collections.MemberKind, s collections.Scope, memberID, actorID string) {
	t.Helper()
	errs := make([]error, 2)
	grant := func(i int, permission string) func() {
		return func() {
			errs[i] = app.RunInTransaction(func(tx core.App) error {
				_, err := collections.SaveMembership(context.Background(), tx, k, s, memberID, permission, permission, actorID, nil)
				return err
			})
		}
	}
	var wg sync.WaitGroup
	wg.Go(grant(0, "read"))
	wg.Go(grant(1, "read_write"))
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestUserMembershipCases(t *testing.T) {
	f := setup(t)

	t.Run("events", func(t *testing.T) {
		t.Run("should derive the event teamId from the document when the context has no authenticated user", func(t *testing.T) {
			c := testutil.Collection(t, f.app, f.admin, "Open", "read_write")
			doc := testutil.Document(t, f.app, c, f.admin, "Doc", nil)
			if _, err := collections.SaveMembership(context.Background(), f.app, collections.UserMember,
				collections.DocumentScope(doc.Id), f.member.Id, "", "read_write", f.member.Id, nil); err != nil {
				t.Fatal(err)
			}
			ev, err := f.app.FindFirstRecordByFilter(events.Collection, "name = 'documents.add_user' && documentId = {:doc}", dbx.Params{"doc": doc.Id})
			if err != nil {
				t.Fatal(err)
			}
			if ev.GetString("teamId") != doc.GetString("teamId") {
				t.Errorf("teamId = %q, want %q", ev.GetString("teamId"), doc.GetString("teamId"))
			}
		})
	})

	t.Run("withCollection scope", func(t *testing.T) {
		t.Run("should return the collection", func(t *testing.T) {
			c := testutil.Collection(t, f.app, f.admin, "Open", "read_write")
			testutil.Save(t, f.app, "user_permissions", map[string]any{
				"outlineCollectionId": c.Id, "userId": f.member.Id, "permission": "read", "createdById": f.member.Id,
			})
			expectCollection(t, f.app, collections.UserMember, c, f.member.Id)
		})
	})

	t.Run("validateLastAdminPermission", func(t *testing.T) {
		t.Run("should not allow the last user and group manager to be removed concurrently", func(t *testing.T) {
			// The collection's creator is its only user manager, and a group
			// manages it too. A workspace admin removes both, so that neither
			// request loses its authorization to the other.
			c := f.create(t, f.as(t, f.member), map[string]any{"name": "Managed"})
			admin := f.as(t, f.admin)
			group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Managers", "teamId": f.team.Id, "createdById": f.admin.Id})
			testutil.Save(t, f.app, "group_permissions", map[string]any{
				"outlineCollectionId": c["id"], "groupId": group.Id, "permission": "admin", "createdById": f.member.Id,
			})

			var removeUser, removeGroup testutil.Response
			var wg sync.WaitGroup
			wg.Go(func() {
				removeUser = admin.Post("/api/collections.remove_user", map[string]any{"id": c["id"], "userId": f.member.Id})
			})
			wg.Go(func() {
				removeGroup = admin.Post("/api/collections.remove_group", map[string]any{"id": c["id"], "groupId": group.Id})
			})
			wg.Wait()

			// Whichever goes first, the other is refused.
			statuses := []int{removeUser.Code, removeGroup.Code}
			refused := removeGroup
			if removeUser.Code != http.StatusOK {
				refused = removeUser
			}
			if statuses[0]+statuses[1] != http.StatusOK+http.StatusBadRequest ||
				refused.JSON["message"] != "At least one user or group must have manage permissions" {
				t.Fatalf("remove_user %d, remove_group %d: %v", statuses[0], statuses[1], refused.JSON)
			}
			managers := testutil.Count(t, f.app, "user_permissions", dbx.HashExp{"outlineCollectionId": c["id"], "permission": "admin"}) +
				testutil.Count(t, f.app, "group_permissions", dbx.HashExp{"outlineCollectionId": c["id"], "permission": "admin", "deletedAt": ""})
			if managers != 1 {
				t.Fatalf("expected one manager left, got %d", managers)
			}
		})
	})

	t.Run("findOneForUpdate", func(t *testing.T) {
		t.Run("should create one membership for concurrent grants", func(t *testing.T) {
			c := testutil.Collection(t, f.app, f.admin, "Open", "read_write")
			grantConcurrently(t, f.app, collections.UserMember, collections.CollectionScope(c.Id), f.member.Id, f.member.Id)
			if n := testutil.Count(t, f.app, "user_permissions", dbx.HashExp{"outlineCollectionId": c.Id, "userId": f.member.Id}); n != 1 {
				t.Fatalf("expected one membership, got %d", n)
			}
		})
	})
}

func TestGroupMembershipCases(t *testing.T) {
	f := setup(t)

	t.Run("withCollection scope", func(t *testing.T) {
		t.Run("should return the collection", func(t *testing.T) {
			c := testutil.Collection(t, f.app, f.admin, "Open", "read_write")
			group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Group", "teamId": f.team.Id, "createdById": f.admin.Id})
			testutil.Save(t, f.app, "group_permissions", map[string]any{
				"outlineCollectionId": c.Id, "groupId": group.Id, "permission": "read", "createdById": f.member.Id,
			})
			expectCollection(t, f.app, collections.GroupMember, c, group.Id)
		})
	})

	t.Run("findOneForUpdate", func(t *testing.T) {
		t.Run("should create one membership for concurrent grants", func(t *testing.T) {
			c := testutil.Collection(t, f.app, f.admin, "Open", "read_write")
			doc := testutil.Document(t, f.app, c, f.admin, "Doc", nil)
			group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Group", "teamId": f.team.Id, "createdById": f.admin.Id})
			grantConcurrently(t, f.app, collections.GroupMember, collections.DocumentScope(doc.Id), group.Id, f.admin.Id)
			if n := testutil.Count(t, f.app, "group_permissions", dbx.HashExp{"documentId": doc.Id, "groupId": group.Id}); n != 1 {
				t.Fatalf("expected one membership, got %d", n)
			}
		})
	})
}

// expectCollection finds the member's membership of c and expands its
// collection, the Go counterpart of the withCollection scope.
func expectCollection(t *testing.T, app core.App, k collections.MemberKind, c *core.Record, memberID string) {
	t.Helper()
	m, err := collections.FindMembership(app, k, collections.CollectionScope(c.Id), memberID)
	if err != nil || m == nil {
		t.Fatalf("membership: %v, %v", m, err)
	}
	if errs := app.ExpandRecord(m, []string{"outlineCollectionId"}, nil); len(errs) > 0 {
		t.Fatal(errs)
	}
	if got := m.ExpandedOne("outlineCollectionId"); got == nil || got.Id != c.Id {
		t.Fatalf("expanded collection %v, want %s", got, c.Id)
	}
}
