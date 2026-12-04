package policy_test

// Ports server/utils/permissions.test.ts.

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func TestPermissionsCases(t *testing.T) {
	app := testutil.App(t)

	// privateDocument builds a user and a document in a private collection.
	privateDocument := func(t *testing.T) (*builder, *core.Record, *core.Record, *core.Record) {
		b := build(t, app)
		team := b.team(nil)
		user := b.user(team, policy.RoleMember)
		c := b.collection(team, nil, map[string]any{"permission": private})
		return b, user, c, b.document(team, nil, c, nil)
	}

	// withMemberships gives the user a read membership of the document and
	// a group (of another workspace, as buildGroup makes) a read_write one,
	// and returns the group membership.
	withMemberships := func(b *builder, user, doc *core.Record) *core.Record {
		other := b.team(nil)
		group := testutil.Save(b.t, app, "groups", map[string]any{
			"name": "Group", "teamId": other.Id, "createdById": b.user(other, policy.RoleMember).Id,
		})
		testutil.Save(b.t, app, "group_users", map[string]any{"groupId": group.Id, "userId": user.Id, "createdById": user.Id})
		b.membership("documentId", doc, user, read)
		return testutil.Save(b.t, app, "group_permissions", map[string]any{
			"documentId": doc.Id, "groupId": group.Id, "permission": readWrite, "createdById": user.Id,
		})
	}

	elevated := func(t *testing.T, user, doc *core.Record, permission string) bool {
		t.Helper()
		got, err := policy.IsElevatedPermission(app, user, doc, permission, "")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	permission := func(t *testing.T, user, doc *core.Record, skip string) string {
		t.Helper()
		got, err := policy.DocumentPermission(app, user, doc, skip)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	t.Run("isElevatedPermission", func(t *testing.T) {
		t.Run("should return false when user has higher permission through collection", func(t *testing.T) {
			b, user, c, doc := privateDocument(t)
			b.membership("outlineCollectionId", c, user, readWrite)
			if elevated(t, user, doc, read) {
				t.Error("got true")
			}
		})

		t.Run("should return false when user has higher permission through document", func(t *testing.T) {
			b, user, _, doc := privateDocument(t)
			withMemberships(b, user, doc)
			if elevated(t, user, doc, read) {
				t.Error("got true")
			}
		})

		t.Run("should return false when user has the same permission", func(t *testing.T) {
			b, user, _, doc := privateDocument(t)
			withMemberships(b, user, doc)
			if elevated(t, user, doc, readWrite) {
				t.Error("got true")
			}
		})

		t.Run("should return true when user has lower permission", func(t *testing.T) {
			b, user, _, doc := privateDocument(t)
			withMemberships(b, user, doc)
			if !elevated(t, user, doc, manage) {
				t.Error("got false")
			}
		})

		t.Run("should return true when user does not have access", func(t *testing.T) {
			_, user, _, doc := privateDocument(t)
			if !elevated(t, user, doc, manage) {
				t.Error("got false")
			}
		})
	})

	t.Run("getDocumentPermission", func(t *testing.T) {
		t.Run("should return the highest provided permission through collection", func(t *testing.T) {
			b, user, c, doc := privateDocument(t)
			b.membership("outlineCollectionId", c, user, readWrite)
			if got := permission(t, user, doc, ""); got != readWrite {
				t.Errorf("got %q", got)
			}
		})

		t.Run("should return the highest provided permission through document", func(t *testing.T) {
			b, user, _, doc := privateDocument(t)
			withMemberships(b, user, doc)
			if got := permission(t, user, doc, ""); got != readWrite {
				t.Errorf("got %q", got)
			}
		})

		t.Run("should return the highest provided permission with skipped membership", func(t *testing.T) {
			b, user, _, doc := privateDocument(t)
			groupMembership := withMemberships(b, user, doc)
			if got := permission(t, user, doc, groupMembership.Id); got != read {
				t.Errorf("got %q", got)
			}
		})

		t.Run("should return undefined when user does not have access", func(t *testing.T) {
			_, user, _, doc := privateDocument(t)
			if got := permission(t, user, doc, ""); got != "" {
				t.Errorf("got %q", got)
			}
		})
	})
}
