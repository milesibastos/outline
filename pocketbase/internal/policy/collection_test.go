package policy_test

// Ports server/policies/collection.test.ts. Subtests are named after the
// Node cases.

import (
	"testing"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

const (
	read      = policy.PermissionRead
	readWrite = policy.PermissionReadWrite
	manage    = policy.PermissionAdmin
	private   = ""
)

func TestCollectionPolicyCases(t *testing.T) {
	app := testutil.App(t)

	// withMember builds a collection with the permission and a user of the
	// role, with a membership of the collection when membership is set, and
	// returns the user's abilities on it.
	withMember := func(t *testing.T, role, permission, membership string, extra map[string]any) map[string]policy.Ability {
		b := build(t, app)
		team := b.team(nil)
		user := b.user(team, role)
		data := map[string]any{"permission": permission}
		for k, v := range extra {
			data[k] = v
		}
		c := b.collection(team, nil, data)
		if membership != "" {
			b.membership("outlineCollectionId", c, user, membership)
		}
		return b.collectionAbilities(user, c)
	}

	t.Run("admin", func(t *testing.T) {
		t.Run("should allow updating collection but not reading documents", func(t *testing.T) {
			check(t, withMember(t, policy.RoleAdmin, private, "", nil), want{
				"readDocument": false, "updateDocument": false, "createDocument": false, "share": false,
				"read": true, "update": true, "archive": true,
			})
		})

		t.Run("should have correct permissions in view only collection", func(t *testing.T) {
			check(t, withMember(t, policy.RoleAdmin, read, "", nil), want{
				"readDocument": true, "share": true, "read": true, "update": true, "archive": true,
				// Admins cannot update documents when everyone has view only access.
				"updateDocument": false, "createDocument": false,
			})
		})
	})

	t.Run("member", func(t *testing.T) {
		t.Run("admin permission", func(t *testing.T) {
			t.Run("should allow member to update collection", func(t *testing.T) {
				check(t, withMember(t, policy.RoleMember, readWrite, manage, nil), all(true,
					"read", "update", "readDocument", "updateDocument", "createDocument", "share", "archive"))
			})
		})

		t.Run("read_write permission", func(t *testing.T) {
			t.Run("should disallow member to update collection", func(t *testing.T) {
				check(t, withMember(t, policy.RoleMember, readWrite, readWrite, nil), want{
					"read": true, "update": false, "readDocument": true, "updateDocument": true,
					"createDocument": true, "archive": false,
				})
			})

			t.Run("should allow read write documents for team member", func(t *testing.T) {
				check(t, withMember(t, policy.RoleMember, readWrite, "", nil), want{
					"read": true, "readDocument": true, "share": true, "update": false, "archive": false,
				})
			})

			t.Run("should override read membership permission", func(t *testing.T) {
				check(t, withMember(t, policy.RoleMember, readWrite, read, nil), want{
					"read": true, "readDocument": true, "share": true, "update": false, "archive": false,
				})
			})
		})

		t.Run("read permission", func(t *testing.T) {
			t.Run("should disallow member to archive collection", func(t *testing.T) {
				check(t, withMember(t, policy.RoleMember, read, read, nil), want{
					"read": true, "update": false, "readDocument": true, "updateDocument": false,
					"createDocument": false, "archive": false,
				})
			})

			t.Run("should allow read permissions for team member", func(t *testing.T) {
				check(t, withMember(t, policy.RoleMember, read, "", nil), want{
					"read": true, "update": false, "share": false, "archive": false,
				})
			})

			t.Run("should allow override with read_write membership permission", func(t *testing.T) {
				check(t, withMember(t, policy.RoleMember, read, readWrite, nil), want{
					"read": true, "readDocument": true, "share": true, "update": false, "archive": false,
				})
			})
		})

		t.Run("no permission", func(t *testing.T) {
			t.Run("should allow no permissions for team member", func(t *testing.T) {
				check(t, withMember(t, policy.RoleMember, private, "", nil), all(false,
					"read", "readDocument", "createDocument", "share", "update", "archive"))
			})

			t.Run("should allow override with team member membership permission", func(t *testing.T) {
				check(t, withMember(t, policy.RoleMember, private, readWrite, nil), want{
					"read": true, "readDocument": true, "createDocument": true, "share": true,
					"update": false, "archive": false,
				})
			})
		})
	})

	t.Run("viewer", func(t *testing.T) {
		t.Run("read_write permission", func(t *testing.T) {
			t.Run("should allow read permissions for viewer", func(t *testing.T) {
				check(t, withMember(t, policy.RoleViewer, readWrite, "", nil), want{
					"read": true, "readDocument": true, "createDocument": false, "update": false,
					"share": false, "archive": false,
				})
			})

			t.Run("should override read membership permission", func(t *testing.T) {
				check(t, withMember(t, policy.RoleViewer, readWrite, readWrite, nil), want{
					"read": true, "readDocument": true, "share": true, "update": false, "archive": false,
				})
			})
		})

		t.Run("read permission", func(t *testing.T) {
			t.Run("should allow override with read_write membership permission", func(t *testing.T) {
				check(t, withMember(t, policy.RoleViewer, read, readWrite, nil), want{
					"read": true, "readDocument": true, "createDocument": true, "share": true,
					"update": false, "archive": false,
				})
			})
		})

		t.Run("no permission", func(t *testing.T) {
			t.Run("should allow no permissions for viewer", func(t *testing.T) {
				check(t, withMember(t, policy.RoleViewer, private, "", nil), all(false, "read", "update", "share", "archive"))
			})

			t.Run("should allow override with team member membership permission", func(t *testing.T) {
				check(t, withMember(t, policy.RoleViewer, private, readWrite, nil), want{
					"read": true, "readDocument": true, "createDocument": true, "share": true,
					"update": false, "archive": false,
				})
			})
		})
	})

	t.Run("guest", func(t *testing.T) {
		t.Run("read_write permission", func(t *testing.T) {
			t.Run("should allow no permissions for guest", func(t *testing.T) {
				check(t, withMember(t, policy.RoleGuest, readWrite, "", nil), all(false,
					"read", "readDocument", "createDocument", "update", "share", "archive"))
			})
		})

		t.Run("should allow override with team member membership permission", func(t *testing.T) {
			check(t, withMember(t, policy.RoleGuest, private, read, nil), want{
				"read": true, "readDocument": true, "createDocument": false, "share": false,
				"update": false, "archive": false,
			})
		})
	})

	t.Run("manage templates", func(t *testing.T) {
		templates := func(t *testing.T, role, permission, templateManagement, membership string) map[string]policy.Ability {
			return withMember(t, role, permission, membership, map[string]any{"templateManagement": templateManagement})
		}

		t.Run("templateManagement is members (read_write)", func(t *testing.T) {
			t.Run("should allow member with read_write membership", func(t *testing.T) {
				check(t, templates(t, policy.RoleMember, private, readWrite, readWrite), all(true, "createTemplate", "manageTemplate"))
			})

			t.Run("should allow viewer with read_write membership", func(t *testing.T) {
				check(t, templates(t, policy.RoleViewer, private, readWrite, readWrite), all(true, "createTemplate", "manageTemplate"))
			})

			t.Run("should disallow viewer without membership in an open collection", func(t *testing.T) {
				check(t, templates(t, policy.RoleViewer, readWrite, readWrite, ""), all(false, "createTemplate", "manageTemplate"))
			})

			t.Run("should disallow guest with read_write membership", func(t *testing.T) {
				check(t, templates(t, policy.RoleGuest, private, readWrite, readWrite), all(false, "createTemplate", "manageTemplate"))
			})
		})

		t.Run("templateManagement is managers (admin)", func(t *testing.T) {
			t.Run("should disallow member with read_write membership", func(t *testing.T) {
				check(t, templates(t, policy.RoleMember, private, manage, readWrite), all(false, "createTemplate", "manageTemplate"))
			})

			t.Run("should allow member with admin membership", func(t *testing.T) {
				check(t, templates(t, policy.RoleMember, private, manage, manage), all(true, "createTemplate", "manageTemplate"))
			})
		})
	})

	t.Run("personal collection", func(t *testing.T) {
		personal := func(t *testing.T) (*builder, *policyTeam) {
			b := build(t, app)
			team := b.team(map[string]any{"personalDocs": true})
			owner := b.user(team, policy.RoleMember)
			return b, &policyTeam{team: team, owner: owner, collection: b.personalCollection(owner)}
		}

		t.Run("should allow the owner to use but not share or remove it", func(t *testing.T) {
			b, p := personal(t)
			w := all(true, "read", "readDocument", "createDocument", "updateDocument", "update", "export", "shareDocument")
			for _, action := range []string{"share", "star", "unstar", "createTemplate", "manageTemplate",
				"manageUsers", "duplicate", "archive", "delete", "move"} {
				w[action] = false
			}
			check(t, b.collectionAbilities(p.owner, p.collection), w)
		})

		t.Run("should allow nothing for a workspace admin", func(t *testing.T) {
			b, p := personal(t)
			checkNothing(t, b.collectionAbilities(b.user(p.team, policy.RoleAdmin), p.collection))
		})

		t.Run("should allow nothing for a workspace admin with a membership", func(t *testing.T) {
			b, p := personal(t)
			admin := b.user(p.team, policy.RoleAdmin)
			testutil.Save(t, app, "user_permissions", map[string]any{
				"outlineCollectionId": p.collection.Id, "userId": admin.Id,
				"permission": manage, "createdById": p.owner.Id,
			})
			checkNothing(t, b.collectionAbilities(admin, p.collection))
		})

		t.Run("should allow nothing for another member", func(t *testing.T) {
			b, p := personal(t)
			checkNothing(t, b.collectionAbilities(b.user(p.team, policy.RoleMember), p.collection))
		})

		t.Run("should be read-only when personal documents are turned off", func(t *testing.T) {
			b, p := personal(t)
			b.setPreference(p.team, "personalDocs", false)
			check(t, b.collectionAbilities(p.owner, p.collection), want{
				"read": true, "readDocument": true,
				"createDocument": false, "updateDocument": false, "createTemplate": false,
			})
		})

		t.Run("should become an ordinary private collection without an owner", func(t *testing.T) {
			b, p := personal(t)
			admin := b.user(p.team, policy.RoleAdmin)
			testutil.Set(t, app, p.collection, "ownerId", "")
			check(t, b.collectionAbilities(admin, p.collection), want{
				"read": true, "update": true, "manageUsers": true, "readDocument": false,
			})
		})

		t.Run("should allow only members to create a personal collection", func(t *testing.T) {
			b := build(t, app)
			team := b.team(nil)
			member := b.user(team, policy.RoleMember)
			viewer := b.user(team, policy.RoleViewer)
			guest := b.user(team, policy.RoleGuest)
			can := func(u *core.Record) bool { return policy.CanCreatePersonalCollection(b.actor(u)) }
			if !can(member) || can(viewer) || can(guest) {
				t.Errorf("createPersonalCollection: member %v, viewer %v, guest %v", can(member), can(viewer), can(guest))
			}

			b.setPreference(team, "personalDocs", false)
			if can(member) {
				t.Error("createPersonalCollection with personal documents off: got true")
			}
		})
	})
}

// policyTeam is a workspace with personal documents on and a member's
// personal collection.
type policyTeam struct {
	team, owner, collection *core.Record
}
