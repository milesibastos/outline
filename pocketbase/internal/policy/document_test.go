package policy_test

// Ports server/policies/document.test.ts. Subtests are named after the
// Node cases.

import (
	"reflect"
	"testing"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// noAccess are the abilities the Node cases expect to be false for a user
// who cannot read the document.
var noAccess = []string{
	"read", "download", "update", "createChildDocument", "manageUsers", "archive",
	"delete", "share", "move", "subscribe", "unsubscribe", "comment",
}

var roles = []string{policy.RoleAdmin, policy.RoleMember, policy.RoleViewer, policy.RoleGuest}

func TestDocumentPolicyCases(t *testing.T) {
	app := testutil.App(t)

	// inCollection builds a published document in a collection with the
	// permission and a user of the role, and returns the user's abilities on
	// it. setup can add memberships before the abilities are read.
	inCollection := func(t *testing.T, role, permission string, setup func(b *builder, user, c, doc *core.Record)) map[string]policy.Ability {
		b := build(t, app)
		team := b.team(nil)
		user := b.user(team, role)
		c := b.collection(team, nil, map[string]any{"permission": permission})
		doc := b.document(team, nil, c, nil)
		if setup != nil {
			setup(b, user, c, doc)
		}
		return b.documentAbilities(user, doc)
	}

	// withDocumentMembership builds a published document in a private
	// collection, in a workspace with the preferences, and gives a user of
	// the role a membership of the document.
	withDocumentMembership := func(t *testing.T, prefs map[string]any, role, permission string) (*builder, *core.Record, *core.Record) {
		b := build(t, app)
		team := b.team(prefs)
		user := b.user(team, role)
		doc := b.document(team, nil, b.collection(team, nil, map[string]any{"permission": private}), nil)
		b.membership("documentId", doc, user, permission)
		return b, user, doc
	}

	t.Run("read_write collection", func(t *testing.T) {
		t.Run("should allow read write permissions for member", func(t *testing.T) {
			w := all(true, "read", "download", "update", "createChildDocument", "archive", "delete", "share", "move", "comment")
			w["manageUsers"] = false
			check(t, inCollection(t, policy.RoleMember, readWrite, nil), w)
		})

		t.Run("should allow user management for collection admins", func(t *testing.T) {
			abilities := inCollection(t, policy.RoleMember, private, func(b *builder, user, c, _ *core.Record) {
				b.membership("outlineCollectionId", c, user, manage)
			})
			check(t, abilities, all(true, "read", "update", "manageUsers"))
		})

		t.Run("should allow user management for workspace admins with read access", func(t *testing.T) {
			check(t, inCollection(t, policy.RoleAdmin, read, nil), want{"read": true, "update": false, "manageUsers": true})
		})

		t.Run("should allow read permissions for viewer", func(t *testing.T) {
			w := all(false, "update", "createChildDocument", "manageUsers", "archive", "delete", "share", "move")
			for _, action := range []string{"read", "download", "subscribe", "unsubscribe", "comment"} {
				w[action] = true
			}
			check(t, inCollection(t, policy.RoleViewer, readWrite, nil), w)
		})

		t.Run("should allow no permissions for guest", func(t *testing.T) {
			check(t, inCollection(t, policy.RoleGuest, readWrite, nil), all(false, noAccess...))
		})
	})

	t.Run("read collection", func(t *testing.T) {
		t.Run("should allow read permissions for team member", func(t *testing.T) {
			w := all(false, "update", "createChildDocument", "archive", "delete", "share", "move")
			for _, action := range []string{"read", "download", "subscribe", "unsubscribe", "comment"} {
				w[action] = true
			}
			check(t, inCollection(t, policy.RoleMember, read, nil), w)
		})

		t.Run("should allow no permissions for guest", func(t *testing.T) {
			check(t, inCollection(t, policy.RoleGuest, read, nil), all(false, noAccess...))
		})
	})

	t.Run("private collection", func(t *testing.T) {
		t.Run("should allow no permissions for team member", func(t *testing.T) {
			check(t, inCollection(t, policy.RoleMember, private, nil), all(false, noAccess...))
		})

		t.Run("should allow no permissions for guest", func(t *testing.T) {
			check(t, inCollection(t, policy.RoleGuest, private, nil), all(false, noAccess...))
		})
	})

	t.Run("membership ids", func(t *testing.T) {
		t.Run("should return the collection membership that grants access", func(t *testing.T) {
			var m *core.Record
			abilities := inCollection(t, policy.RoleMember, private, func(b *builder, user, c, _ *core.Record) {
				m = b.membership("outlineCollectionId", c, user, readWrite)
			})
			for _, action := range []string{"read", "update"} {
				if got := abilities[action]; !reflect.DeepEqual(got, []string{m.Id}) {
					t.Errorf("%s: got %#v, want [%s]", action, got, m.Id)
				}
			}
		})

		t.Run("should return the document membership that grants access", func(t *testing.T) {
			var m *core.Record
			abilities := inCollection(t, policy.RoleMember, private, func(b *builder, user, _, doc *core.Record) {
				m = b.membership("documentId", doc, user, read)
			})
			if got := abilities["read"]; !reflect.DeepEqual(got, []string{m.Id}) {
				t.Errorf("read: got %#v, want [%s]", got, m.Id)
			}
		})
	})

	t.Run("duplicate", func(t *testing.T) {
		t.Run("should allow members to duplicate from a read-write collection", func(t *testing.T) {
			check(t, inCollection(t, policy.RoleMember, readWrite, nil), want{"duplicate": true})
		})

		t.Run("should allow members to duplicate from a read-only collection", func(t *testing.T) {
			check(t, inCollection(t, policy.RoleMember, read, nil), want{"duplicate": true})
		})

		t.Run("should allow guests to duplicate documents they can update", func(t *testing.T) {
			b, user, doc := withDocumentMembership(t, nil, policy.RoleGuest, readWrite)
			check(t, b.documentAbilities(user, doc), want{"update": true, "duplicate": true})
		})

		t.Run("should not allow guests to duplicate read-only documents", func(t *testing.T) {
			b, user, doc := withDocumentMembership(t, nil, policy.RoleGuest, read)
			check(t, b.documentAbilities(user, doc), want{"read": true, "update": false, "duplicate": false})
		})
	})

	t.Run("draft in collection", func(t *testing.T) {
		// draft builds a draft of an author in an open collection.
		draft := func(t *testing.T) (*builder, *core.Record, *core.Record, *core.Record) {
			b := build(t, app)
			team := b.team(nil)
			author := b.user(team, policy.RoleMember)
			return b, team, author, b.draft(team, author, b.collection(team, nil, nil))
		}

		t.Run("should allow no permissions for another collection member", func(t *testing.T) {
			b, team, _, doc := draft(t)
			check(t, b.documentAbilities(b.user(team, policy.RoleMember), doc),
				all(false, "read", "update", "publish", "delete", "move", "share", "manageUsers"))
		})

		t.Run("should allow no permissions for a workspace admin", func(t *testing.T) {
			b, team, _, doc := draft(t)
			check(t, b.documentAbilities(b.user(team, policy.RoleAdmin), doc), all(false, "read", "update", "delete"))
		})

		t.Run("should allow access for the creator", func(t *testing.T) {
			b, _, author, doc := draft(t)
			check(t, b.documentAbilities(author, doc), all(true, "read", "update", "publish", "delete"))
		})

		t.Run("should allow access for a member with a direct membership", func(t *testing.T) {
			b, team, _, doc := draft(t)
			user := b.user(team, policy.RoleMember)
			b.membership("documentId", doc, user, readWrite)
			check(t, b.documentAbilities(user, doc), all(true, "read", "update"))
		})

		t.Run("should not allow another collection member to restore", func(t *testing.T) {
			b, team, _, doc := draft(t)
			b.destroy(doc)
			check(t, b.documentAbilities(b.user(team, policy.RoleMember), doc), want{"restore": false})
		})
	})

	// buildDraftDocument without a collection builds one for the document's
	// creator, so these drafts are in an open collection too.
	t.Run("no collection", func(t *testing.T) {
		noCollection := []string{
			"read", "download", "update", "createChildDocument", "archive", "delete",
			"share", "move", "subscribe", "unsubscribe", "comment",
		}

		t.Run("should allow no permissions for team member", func(t *testing.T) {
			b := build(t, app)
			team := b.team(nil)
			check(t, b.documentAbilities(b.user(team, policy.RoleMember), b.draft(team, nil, nil)), all(false, noCollection...))
		})

		t.Run("should allow no permissions for guest", func(t *testing.T) {
			b := build(t, app)
			team := b.team(nil)
			check(t, b.documentAbilities(b.user(team, policy.RoleGuest), b.draft(team, nil, nil)), all(false, noCollection...))
		})

		t.Run("should allow edit permissions for creator", func(t *testing.T) {
			b := build(t, app)
			team := b.team(nil)
			user := b.user(team, policy.RoleMember)
			w := all(true, noCollection...)
			w["createChildDocument"] = false
			w["archive"] = false
			check(t, b.documentAbilities(user, b.draft(team, user, nil)), w)
		})
	})

	t.Run("archived document", func(t *testing.T) {
		t.Run("should have correct permissions", func(t *testing.T) {
			b := build(t, app)
			team := b.team(nil)
			user := b.user(team, policy.RoleMember)
			doc := b.document(team, user, nil, map[string]any{"archivedAt": "2024-01-01 00:00:00.000Z"})
			w := all(true, "read", "download", "delete", "unsubscribe", "unarchive", "manageUsers")
			for _, action := range []string{"update", "createChildDocument", "archive", "share", "move", "comment"} {
				w[action] = false
			}
			check(t, b.documentAbilities(user, doc), w)
		})

		for _, role := range []string{policy.RoleViewer, policy.RoleGuest} {
			t.Run("should not allow "+role+" with read_write membership to restore", func(t *testing.T) {
				b := build(t, app)
				team := b.team(nil)
				user := b.user(team, role)
				c := b.collection(team, nil, map[string]any{"permission": private})
				archived := b.document(team, nil, c, map[string]any{"archivedAt": "2024-01-01 00:00:00.000Z"})
				deleted := b.document(team, nil, c, nil)
				for _, doc := range []*core.Record{archived, deleted} {
					b.membership("documentId", doc, user, readWrite)
				}
				b.destroy(deleted)
				check(t, b.documentAbilities(user, archived), want{"unarchive": false})
				check(t, b.documentAbilities(user, deleted), want{"restore": false})
			})
		}
	})

	t.Run("read document", func(t *testing.T) {
		readOnly := all(false, "update", "createChildDocument", "manageUsers", "archive", "delete", "share", "move")
		for _, action := range []string{"read", "download", "subscribe", "unsubscribe", "comment"} {
			readOnly[action] = true
		}
		for _, role := range roles {
			// Like the Node case, the user is a member whatever the role in
			// its title.
			t.Run("should allow read permissions for "+role, func(t *testing.T) {
				b, user, doc := withDocumentMembership(t, nil, policy.RoleMember, read)
				check(t, b.documentAbilities(user, doc), readOnly)
			})
		}
	})

	commentingEveryone := map[string]any{"commenting": policy.CommentingEveryone}

	t.Run("read_write document", func(t *testing.T) {
		readWriteAbilities := all(true, "read", "download", "update", "delete", "subscribe", "unsubscribe",
			"comment", "createChildDocument", "move")
		for _, role := range roles[1:] {
			t.Run("should allow write permissions for "+role, func(t *testing.T) {
				b, user, doc := withDocumentMembership(t, commentingEveryone, role, readWrite)
				w := want{"manageUsers": false, "archive": false, "share": false}
				for action, allowed := range readWriteAbilities {
					w[action] = allowed
				}
				check(t, b.documentAbilities(user, doc), w)
			})
		}

		t.Run("should allow write permissions for admin", func(t *testing.T) {
			b, user, doc := withDocumentMembership(t, nil, policy.RoleAdmin, readWrite)
			w := want{"manageUsers": true, "archive": true, "share": false}
			for action, allowed := range readWriteAbilities {
				w[action] = allowed
			}
			check(t, b.documentAbilities(user, doc), w)
		})
	})

	t.Run("commenting access", func(t *testing.T) {
		guestWithRead := func(t *testing.T, commenting string) map[string]policy.Ability {
			b, user, doc := withDocumentMembership(t, map[string]any{"commenting": commenting}, policy.RoleGuest, read)
			return b.documentAbilities(user, doc)
		}

		t.Run("should allow guest with read access to comment when members and guests", func(t *testing.T) {
			// Commenting does not require write access.
			check(t, guestWithRead(t, policy.CommentingEveryone), want{"read": true, "comment": true, "update": false})
		})

		t.Run("should not allow guest with read access to comment when members only", func(t *testing.T) {
			check(t, guestWithRead(t, policy.CommentingMembers), want{"read": true, "comment": false})
		})

		t.Run("should not allow guest with read access to comment when disabled", func(t *testing.T) {
			check(t, guestWithRead(t, policy.CommentingNone), want{"read": true, "comment": false})
		})

		t.Run("should not allow guest without document access to comment when members and guests", func(t *testing.T) {
			b := build(t, app)
			team := b.team(commentingEveryone)
			user := b.user(team, policy.RoleGuest)
			doc := b.document(team, nil, b.collection(team, nil, map[string]any{"permission": private}), nil)
			check(t, b.documentAbilities(user, doc), want{"read": false, "comment": false})
		})

		t.Run("should allow member with read access to comment when members only (default)", func(t *testing.T) {
			b, user, doc := withDocumentMembership(t, nil, policy.RoleMember, read)
			check(t, b.documentAbilities(user, doc), want{"read": true, "comment": true})
		})

		t.Run("should not allow member with read access to comment when disabled", func(t *testing.T) {
			b, user, doc := withDocumentMembership(t, map[string]any{"commenting": policy.CommentingNone}, policy.RoleMember, read)
			check(t, b.documentAbilities(user, doc), want{"read": true, "comment": false})
		})
	})

	t.Run("manage document", func(t *testing.T) {
		for _, role := range roles {
			t.Run("should allow write permissions, user management, and sub-document creation for "+role, func(t *testing.T) {
				b, user, doc := withDocumentMembership(t, commentingEveryone, role, manage)
				w := all(true, "read", "download", "update", "delete", "subscribe", "unsubscribe", "comment",
					"createChildDocument", "manageUsers", "archive", "move")
				w["share"] = false
				check(t, b.documentAbilities(user, doc), w)
			})
		}
	})

	t.Run("personal collection", func(t *testing.T) {
		// personal builds a document in a member's personal collection.
		personal := func(t *testing.T) (*builder, *core.Record, *core.Record, *core.Record) {
			b := build(t, app)
			team := b.team(map[string]any{"personalDocs": true})
			owner := b.user(team, policy.RoleMember)
			return b, team, owner, b.document(team, owner, b.personalCollection(owner), nil)
		}

		t.Run("should allow the owner full access", func(t *testing.T) {
			b, _, owner, doc := personal(t)
			w := all(true, "read", "update", "move", "archive", "delete", "share", "manageUsers")
			for _, action := range []string{"unpublish", "updateInsights", "pin", "unpin", "pinToHome"} {
				w[action] = false
			}
			check(t, b.documentAbilities(owner, doc), w)
		})

		t.Run("should allow nothing for a workspace admin", func(t *testing.T) {
			b, team, _, doc := personal(t)
			checkNothing(t, b.documentAbilities(b.user(team, policy.RoleAdmin), doc))
		})

		t.Run("should not allow a workspace admin to permanently delete", func(t *testing.T) {
			b, team, owner, doc := personal(t)
			admin := b.user(team, policy.RoleAdmin)
			b.destroy(doc)
			check(t, b.documentAbilities(admin, doc), want{"permanentDelete": false})
			check(t, b.documentAbilities(owner, doc), want{"restore": true})
		})

		// grant gives a new user of the role a membership of the document
		// from its owner.
		grant := func(b *builder, team, owner, doc *core.Record, role, permission string) *core.Record {
			user := b.user(team, role)
			testutil.Save(b.t, b.app, "user_permissions", map[string]any{
				"documentId": doc.Id, "userId": user.Id, "permission": permission, "createdById": owner.Id,
			})
			return user
		}

		t.Run("should allow a collaborator through a document membership", func(t *testing.T) {
			b, team, owner, doc := personal(t)
			collaborator := grant(b, team, owner, doc, policy.RoleMember, readWrite)
			check(t, b.documentAbilities(collaborator, doc), want{"read": true, "update": true, "manageUsers": false})
		})

		for _, permission := range []string{read, readWrite} {
			t.Run("should not allow a workspace admin with "+permission+" membership to manage users", func(t *testing.T) {
				b, team, owner, doc := personal(t)
				admin := grant(b, team, owner, doc, policy.RoleAdmin, permission)
				check(t, b.documentAbilities(admin, doc), want{"read": true, "manageUsers": false, "archive": false})
			})
		}

		t.Run("should allow a workspace admin with admin membership to manage users", func(t *testing.T) {
			b, team, owner, doc := personal(t)
			admin := grant(b, team, owner, doc, policy.RoleAdmin, manage)
			check(t, b.documentAbilities(admin, doc), want{"manageUsers": true})
		})

		t.Run("should be read-only when personal documents are turned off", func(t *testing.T) {
			b, team, owner, doc := personal(t)
			collaborator := grant(b, team, owner, doc, policy.RoleMember, readWrite)
			b.setPreference(team, "personalDocs", false)
			check(t, b.documentAbilities(owner, doc), want{
				"read": true, "update": false, "createChildDocument": false,
				"move": true, "archive": true, "delete": true,
			})
			check(t, b.documentAbilities(collaborator, doc), want{"read": true, "update": false, "move": false})
		})
	})

	t.Run("document owners", func(t *testing.T) {
		// owned builds a document in a private collection, owned by a member
		// when isOwner is set, and gives the member a membership of it with
		// the permission unless it is empty.
		owned := func(t *testing.T, permission string, isOwner bool) map[string]policy.Ability {
			b := build(t, app)
			team := b.team(nil)
			member := b.user(team, policy.RoleMember)
			owners := []string{}
			if isOwner {
				owners = []string{member.Id}
			}
			c := b.collection(team, nil, map[string]any{"permission": private})
			doc := b.document(team, nil, c, map[string]any{"ownerIds": owners})
			if permission != "" {
				b.membership("documentId", doc, member, permission)
			}
			return b.documentAbilities(member, doc)
		}

		t.Run("should allow an owner with edit access to manage the document", func(t *testing.T) {
			check(t, owned(t, readWrite, true), all(true, "update", "manageUsers", "manageOwners", "archive"))
		})

		t.Run("should not allow an editor that is not an owner to manage the document", func(t *testing.T) {
			check(t, owned(t, readWrite, false), want{
				"update": true, "manageUsers": false, "manageOwners": false, "archive": false,
			})
		})

		t.Run("should not grant an owner with read access any further abilities", func(t *testing.T) {
			check(t, owned(t, read, true), want{
				"read": true, "update": false, "manageUsers": false, "manageOwners": false, "archive": false,
			})
		})

		t.Run("should not grant access to an owner without a membership", func(t *testing.T) {
			check(t, owned(t, "", true), want{"read": false, "manageUsers": false})
		})
	})
}
