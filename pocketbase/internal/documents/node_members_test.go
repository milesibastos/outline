package documents_test

// These tests port the documents.users, documents.documents, "document
// permission management authorization" and "document owners" tests of
// server/routes/api/documents/documents.test.ts. Each subtest is named after
// the Node test it ports.

import (
	"net/http"
	"slices"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// named is buildUser with a name.
func (f *fixture) named(t *testing.T, team *core.Record, name, role string) *core.Record {
	t.Helper()
	u := f.buildUser(t, team, role)
	testutil.Set(t, f.app, u, "name", name)
	return u
}

// collectionMembership is UserMembership.create (GroupMembership.create
// for a group) on collection c.
func (f *fixture) collectionMembership(t *testing.T, c, member, creator *core.Record, permission string) *core.Record {
	t.Helper()
	table, key := "user_permissions", "userId"
	if member.Collection().Name == "groups" {
		table, key = "group_permissions", "groupId"
	}
	return testutil.Save(t, f.app, table, map[string]any{key: member.Id, "outlineCollectionId": c.Id, "createdById": creator.Id, "permission": permission})
}

// ownerEvents returns the name and userId of the document's owner events.
func (f *fixture) ownerEvents(t *testing.T, documentID string, names ...string) [][2]string {
	t.Helper()
	var recs []*core.Record
	err := f.app.RecordQuery("events").
		Where(dbx.HashExp{"documentId": documentID}).
		AndWhere(dbx.In("name", toAny(names)...)).
		OrderBy("createdAt ASC", "rowid ASC").All(&recs)
	if err != nil {
		t.Fatal(err)
	}
	out := make([][2]string, len(recs))
	for i, r := range recs {
		out[i] = [2]string{r.GetString("name"), r.GetString("userId")}
	}
	return out
}

func toAny(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

func ownerIDsOf(t *testing.T, f *fixture, d *core.Record) []string {
	t.Helper()
	return f.find(t, "documents", d.Id).GetStringSlice("ownerIds")
}

func TestNodeDocumentsUsers(t *testing.T) {
	f := setup(t)

	t.Run("should return all users when collection is not private", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		team := f.teamOf(t, user)
		c := f.buildCollection(t, user, "read_write", "")
		d := f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		alan, bret, ken := f.named(t, team, "Alan Kay", ""), f.named(t, team, "Bret Victor", ""), f.named(t, team, "Ken Thompson", "")
		ids := listIDs(expectLen(t, f.as(t, user).Post("/api/documents.users", map[string]any{"id": d.Id}), 4))
		for _, u := range []*core.Record{alan, bret, ken, user} {
			if !slices.Contains(ids, u.Id) {
				t.Fatalf("expected %s in %v", u.GetString("name"), ids)
			}
		}
	})

	t.Run("should return collection users when collection is private", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		team := f.teamOf(t, user)
		c := f.buildCollection(t, user, "", "")
		d := f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		alan, ken := f.named(t, team, "Alan Kay", ""), f.named(t, team, "Ken", "")
		f.named(t, team, "Bret Victor", "")
		f.collectionMembership(t, c, alan, alan, "read_write")
		f.documentMembership(t, d, ken, ken, "read_write")
		ids := listIDs(expectLen(t, f.as(t, user).Post("/api/documents.users", map[string]any{"id": d.Id}), 3))
		for _, u := range []*core.Record{user, alan, ken} {
			if !slices.Contains(ids, u.Id) {
				t.Fatalf("expected %s in %v", u.GetString("name"), ids)
			}
		}
	})

	// privateWithMembers is the setup of the query and userId tests: a
	// private collection with Alan, Bret and Ken as readers and a group of
	// Ken (and Jamie, with jamieInGroup) as an editor.
	privateWithMembers := func(t *testing.T, jamieInGroup bool) (user, d *core.Record, people map[string]*core.Record) {
		user = f.named(t, nil, "zzz", "")
		team := f.teamOf(t, user)
		c := f.buildCollection(t, user, "", "")
		d = f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		people = map[string]*core.Record{
			"alan": f.named(t, team, "Alan Kay", ""), "bret": f.named(t, team, "Brët Victor", ""),
			"ken": f.named(t, team, "Ken Thompsoń", ""), "jamie": f.named(t, team, "Jámie Zawinsky", ""),
		}
		members := []*core.Record{people["ken"]}
		if jamieInGroup {
			members = append(members, people["jamie"])
		}
		group := f.buildGroup(t, user, members...)
		for _, name := range []string{"alan", "bret", "ken"} {
			f.collectionMembership(t, c, people[name], user, "read")
		}
		f.collectionMembership(t, c, group, user, "read_write")
		return user, d, people
	}

	t.Run("should return document users with names matching the search query", func(t *testing.T) {
		user, d, people := privateWithMembers(t, true)
		data := expectLen(t, f.as(t, user).Post("/api/documents.users", map[string]any{"id": d.Id, "query": "Al"}), 1)
		if data[0]["id"] != people["alan"].Id || data[0]["name"] != "Alan Kay" {
			t.Fatalf("unexpected result %v", data[0])
		}
		data = expectLen(t, f.as(t, user).Post("/api/documents.users", map[string]any{"id": d.Id, "query": "e"}), 3)
		names := titlesOf(data, "name")
		for _, name := range []string{"bret", "ken", "jamie"} {
			if !slices.Contains(listIDs(data), people[name].Id) || !slices.Contains(names, people[name].GetString("name")) {
				t.Fatalf("expected %s in %v", name, names)
			}
		}
	})

	t.Run("should return document users with id matching userId", func(t *testing.T) {
		user, d, people := privateWithMembers(t, false)
		data := expectLen(t, f.as(t, user).Post("/api/documents.users", map[string]any{"id": d.Id, "userId": people["alan"].Id}), 1)
		if data[0]["id"] != people["alan"].Id || data[0]["name"] != "Alan Kay" {
			t.Fatalf("unexpected result %v", data[0])
		}
		expectLen(t, f.as(t, user).Post("/api/documents.users", map[string]any{"id": d.Id, "userId": people["jamie"].Id}), 0)
	})

	t.Run("should not return suspended or guest users", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		team := f.teamOf(t, user)
		c := f.buildCollection(t, user, "", "")
		d := f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		alan, bret, ken := f.named(t, team, "Alan Kay", ""), f.named(t, team, "Bret Victor", ""), f.named(t, team, "Ken Thompson", "")
		f.named(t, team, "Guest", "guest")
		for _, u := range []*core.Record{alan, bret, ken} {
			f.collectionMembership(t, c, u, user, "read")
		}
		testutil.Set(t, f.app, alan, "suspendedAt", types.NowDateTime())

		ids := listIDs(expectLen(t, f.as(t, user).Post("/api/documents.users", map[string]any{"id": d.Id}), 3))
		if slices.Contains(ids, alan.Id) || !slices.Contains(ids, bret.Id) || !slices.Contains(ids, ken.Id) {
			t.Fatalf("unexpected ids %v", ids)
		}
	})

	t.Run("should not allow guests to list users", func(t *testing.T) {
		owner := f.buildUser(t, nil, "")
		guest := f.buildUser(t, f.teamOf(t, owner), "guest")
		c := f.buildCollection(t, owner, "read_write", "")
		d := f.buildDocument(t, owner, map[string]any{"collectionId": c.Id})
		f.documentMembership(t, d, guest, owner, "read")
		f.as(t, guest).Post("/api/documents.users", map[string]any{"id": d.Id}).Expect(t, http.StatusForbidden)
	})
}

func titlesOf(items []map[string]any, key string) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i], _ = it[key].(string)
	}
	return out
}

// "document permission management authorization"
func TestNodeDocumentPermissionManagement(t *testing.T) {
	f := setup(t)

	type subject struct{ actor, document, member, group *core.Record }
	expectManage := func(t *testing.T, s subject, can bool) {
		t.Helper()
		status, permission := http.StatusOK, any(nil)
		if !can {
			status, permission = http.StatusForbidden, "read_write"
			f.documentMembership(t, s.document, s.member, s.actor, "read")
			f.documentMembership(t, s.document, s.group, s.actor, "read")
		}
		client := f.as(t, s.actor)
		with := func(body map[string]any) map[string]any {
			if permission != nil {
				body["permission"] = permission
			}
			return body
		}
		client.Post("/api/documents.add_user", with(map[string]any{"id": s.document.Id, "userId": s.member.Id})).Expect(t, status)
		client.Post("/api/documents.remove_user", map[string]any{"id": s.document.Id, "userId": s.member.Id}).Expect(t, status)
		client.Post("/api/documents.add_group", with(map[string]any{"id": s.document.Id, "groupId": s.group.Id})).Expect(t, status)
		client.Post("/api/documents.remove_group", map[string]any{"id": s.document.Id, "groupId": s.group.Id}).Expect(t, status)
	}
	// build is the shared setup: a document in a collection of permission
	// by another user of team.
	build := func(t *testing.T, team, actor *core.Record, permission string) subject {
		creator := f.buildUser(t, team, "admin")
		c := f.buildCollection(t, creator, permission, "")
		d := f.buildDocument(t, creator, map[string]any{"collectionId": c.Id})
		return subject{actor: actor, document: d, member: f.buildUser(t, team, ""), group: f.buildGroup(t, creator)}
	}

	t.Run("should prevent collection read_write members from managing document users and groups", func(t *testing.T) {
		team := f.buildTeam(t)
		expectManage(t, build(t, team, f.buildUser(t, team, ""), "read_write"), false)
	})

	t.Run("should allow collection admins to manage document users and groups", func(t *testing.T) {
		team := f.buildTeam(t)
		actor := f.buildUser(t, team, "")
		s := build(t, team, actor, "")
		c := f.find(t, "collections", s.document.GetString("outlineCollectionId"))
		f.collectionMembership(t, c, actor, f.find(t, "users", s.document.GetString("createdById")), "admin")
		expectManage(t, s, true)
	})

	t.Run("should allow workspace admins with read access to manage document users and groups", func(t *testing.T) {
		team := f.buildTeam(t)
		expectManage(t, build(t, team, f.buildUser(t, team, "admin"), "read"), true)
	})

	t.Run("should allow direct document admins to manage users and groups", func(t *testing.T) {
		team := f.buildTeam(t)
		actor := f.buildUser(t, team, "")
		s := build(t, team, actor, "")
		f.documentMembership(t, s.document, actor, actor, "admin")
		expectManage(t, s, true)
	})

	t.Run("should prevent direct document read_write members from managing users and groups", func(t *testing.T) {
		team := f.buildTeam(t)
		actor := f.buildUser(t, team, "")
		s := build(t, team, actor, "")
		f.documentMembership(t, s.document, actor, actor, "read_write")
		expectManage(t, s, false)
	})
}

func TestNodeDocumentsDocuments(t *testing.T) {
	f := setup(t)

	t.Run("should return document tree for a document in a collection", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c := f.buildCollection(t, user, "read_write", "")
		parent := f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		child1 := f.buildDocument(t, user, map[string]any{"collectionId": c.Id, "parentDocumentId": parent.Id, "title": "Child 1"})
		child2 := f.buildDocument(t, user, map[string]any{"collectionId": c.Id, "parentDocumentId": parent.Id, "title": "Child 2"})
		data := f.as(t, user).Post("/api/documents.documents", map[string]any{"id": parent.Id}).Expect(t, http.StatusOK).Data()
		var childIDs []string
		for _, n := range data["children"].([]any) {
			childIDs = append(childIDs, n.(map[string]any)["id"].(string))
		}
		if data["id"] != parent.Id || !slices.Contains(childIDs, child1.Id) || !slices.Contains(childIDs, child2.Id) {
			t.Fatalf("unexpected tree %v", data)
		}
	})

	t.Run("should have empty children nodes if document has no children", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c := f.buildCollection(t, user, "read_write", "")
		parent := f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		data := f.as(t, user).Post("/api/documents.documents", map[string]any{"id": parent.Id}).Expect(t, http.StatusOK).Data()
		if data["id"] != parent.Id || len(data["children"].([]any)) != 0 {
			t.Fatalf("unexpected tree %v", data)
		}
	})

	t.Run("should return undefined if document is not part of a collection", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, map[string]any{"collectionId": nil})
		res := f.as(t, user).Post("/api/documents.documents", map[string]any{"id": d.Id}).Expect(t, http.StatusOK)
		if _, ok := res.JSON["data"]; ok {
			t.Fatalf("expected no data, got %v", res.JSON)
		}
	})

	t.Run("should require authentication", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		parent := f.buildDocument(t, user, nil)
		f.as(t, nil).Post("/api/documents.documents", map[string]any{"id": parent.Id}).
			ExpectError(t, http.StatusUnauthorized, "Authentication required")
	})

	t.Run("should return 403 if user does not have access to the document", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		other := f.buildUser(t, nil, "")
		c := f.buildCollection(t, other, "", "")
		parent := f.buildDocument(t, other, map[string]any{"collectionId": c.Id})
		f.as(t, user).Post("/api/documents.documents", map[string]any{"id": parent.Id}).
			ExpectError(t, http.StatusForbidden, "Authorization error")
	})
}

// "document owners"
func TestNodeDocumentOwners(t *testing.T) {
	f := setup(t)

	t.Run("should set owners when creating a document", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		owner := f.buildUser(t, f.teamOf(t, user), "")
		data := f.as(t, user).Post("/api/documents.create", map[string]any{"title": "Owned", "ownerIds": []string{owner.Id, owner.Id}}).Expect(t, http.StatusOK).Data()
		if !jsonEqual(t, data["ownerIds"], []string{owner.Id}) {
			t.Fatalf("unexpected ownerIds %v", data["ownerIds"])
		}
		if got := f.ownerEvents(t, data["id"].(string), "documents.add_owner"); !slices.Equal(got, [][2]string{{"documents.add_owner", owner.Id}}) {
			t.Fatalf("unexpected events %v", got)
		}
	})

	t.Run("should not allow an editor to create a document they own", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c := f.buildCollection(t, f.buildUser(t, f.teamOf(t, user), ""), "read_write", "")
		f.as(t, user).Post("/api/documents.create", map[string]any{"title": "Owned", "collectionId": c.Id, "publish": true, "ownerIds": []string{user.Id}}).
			Expect(t, http.StatusForbidden)
		if n := f.count(t, "documents", dbx.HashExp{"outlineCollectionId": c.Id}); n != 0 {
			t.Fatalf("expected no documents, got %d", n)
		}
	})

	t.Run("should allow a user that can manage the document to change owners", func(t *testing.T) {
		admin := f.buildUser(t, nil, "admin")
		team := f.teamOf(t, admin)
		owner, other := f.buildUser(t, team, ""), f.buildUser(t, team, "admin")
		d := f.buildDocument(t, admin, map[string]any{"ownerIds": []string{owner.Id}})

		res := f.as(t, admin).Post("/api/documents.update", map[string]any{"id": d.Id, "ownerIds": []string{other.Id}}).Expect(t, http.StatusOK)
		if !jsonEqual(t, res.Data()["ownerIds"], []string{other.Id}) || abilities(res, 0)["manageOwners"] != true {
			t.Fatalf("unexpected response %v", res.JSON)
		}
		if got := ownerIDsOf(t, f, d); !slices.Equal(got, []string{other.Id}) {
			t.Fatalf("unexpected ownerIds %v", got)
		}
		got := f.ownerEvents(t, d.Id, "documents.add_owner", "documents.remove_owner")
		if len(got) != 2 || !slices.Contains(got, [2]string{"documents.add_owner", other.Id}) || !slices.Contains(got, [2]string{"documents.remove_owner", owner.Id}) {
			t.Fatalf("unexpected events %v", got)
		}
	})

	t.Run("should not allow an editor to send owners, even when unchanged", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		team := f.teamOf(t, user)
		owner := f.buildUser(t, team, "")
		creator := f.buildUser(t, team, "")
		c := f.buildCollection(t, creator, "read_write", "")
		d := f.buildDocument(t, creator, map[string]any{"collectionId": c.Id, "ownerIds": []string{owner.Id}})
		f.as(t, user).Post("/api/documents.update", map[string]any{"id": d.Id, "title": "Renamed", "ownerIds": []string{owner.Id}}).Expect(t, http.StatusForbidden)
		if f.find(t, "documents", d.Id).GetString("title") == "Renamed" {
			t.Fatal("expected the title unchanged")
		}
	})

	for _, tc := range []struct {
		name  string
		build func(t *testing.T, team *core.Record) *core.Record
	}{
		{"a viewer", func(t *testing.T, team *core.Record) *core.Record { return f.buildUser(t, team, "viewer") }},
		{"a guest", func(t *testing.T, team *core.Record) *core.Record { return f.buildUser(t, team, "guest") }},
		{"a suspended user", func(t *testing.T, team *core.Record) *core.Record {
			u := f.buildUser(t, team, "")
			testutil.Set(t, f.app, u, "suspendedAt", types.NowDateTime())
			return u
		}},
		{"a user in another team", func(t *testing.T, _ *core.Record) *core.Record { return f.buildUser(t, nil, "") }},
	} {
		t.Run("should not allow "+tc.name+" to be an owner", func(t *testing.T) {
			admin := f.buildUser(t, nil, "admin")
			candidate := tc.build(t, f.teamOf(t, admin))
			d := f.buildDocument(t, admin, nil)
			f.as(t, admin).Post("/api/documents.update", map[string]any{"id": d.Id, "ownerIds": []string{candidate.Id}}).Expect(t, http.StatusBadRequest)
			if got := ownerIDsOf(t, f, d); len(got) != 0 {
				t.Fatalf("unexpected ownerIds %v", got)
			}
		})
	}

	t.Run("should allow owners to be changed when an existing owner is suspended", func(t *testing.T) {
		admin := f.buildUser(t, nil, "admin")
		team := f.teamOf(t, admin)
		suspended, other := f.buildUser(t, team, ""), f.buildUser(t, team, "")
		d := f.buildDocument(t, admin, map[string]any{"ownerIds": []string{suspended.Id}})
		testutil.Set(t, f.app, suspended, "suspendedAt", types.NowDateTime())

		client := f.as(t, admin)
		client.Post("/api/documents.update", map[string]any{"id": d.Id, "ownerIds": []string{suspended.Id, other.Id}}).Expect(t, http.StatusOK)
		if got := ownerIDsOf(t, f, d); !slices.Equal(got, []string{suspended.Id, other.Id}) {
			t.Fatalf("unexpected ownerIds %v", got)
		}
		client.Post("/api/documents.update", map[string]any{"id": d.Id, "ownerIds": []string{other.Id}}).Expect(t, http.StatusOK)
		if got := ownerIDsOf(t, f, d); !slices.Equal(got, []string{other.Id}) {
			t.Fatalf("unexpected ownerIds %v", got)
		}
	})

	t.Run("should give added owners the manage permission", func(t *testing.T) {
		admin := f.buildUser(t, nil, "admin")
		owner := f.buildUser(t, f.teamOf(t, admin), "")
		d := f.buildDocument(t, admin, nil)
		f.as(t, admin).Post("/api/documents.update", map[string]any{"id": d.Id, "ownerIds": []string{owner.Id, admin.Id}}).Expect(t, http.StatusOK)

		memberships, err := f.app.FindAllRecords("user_permissions", dbx.HashExp{"documentId": d.Id})
		if err != nil {
			t.Fatal(err)
		}
		var got [][2]string
		for _, m := range memberships {
			got = append(got, [2]string{m.GetString("userId"), m.GetString("permission")})
		}
		if len(got) != 2 || !slices.Contains(got, [2]string{owner.Id, "admin"}) || !slices.Contains(got, [2]string{admin.Id, "admin"}) {
			t.Fatalf("unexpected memberships %v", got)
		}
	})

	// addUser posts documents.add_user and returns the membership's
	// permission and the document's ownerIds from the response.
	addUser := func(t *testing.T, actor *core.Record, body map[string]any, status int) (string, []any) {
		t.Helper()
		data := f.as(t, actor).Post("/api/documents.add_user", body).Expect(t, status).Data()
		if status != http.StatusOK {
			return "", nil
		}
		membership := data["memberships"].([]any)[0].(map[string]any)
		doc := data["documents"].([]any)[0].(map[string]any)
		ownerIDs, _ := doc["ownerIds"].([]any)
		return membership["permission"].(string), ownerIDs
	}

	t.Run("should add an owner with documents.add_user", func(t *testing.T) {
		admin := f.buildUser(t, nil, "admin")
		owner := f.buildUser(t, f.teamOf(t, admin), "")
		d := f.buildDocument(t, admin, nil)
		f.documentMembership(t, d, owner, admin, "read")
		permission, ownerIDs := addUser(t, admin, map[string]any{"id": d.Id, "userId": owner.Id, "owner": true}, http.StatusOK)
		if permission != "admin" || !jsonEqual(t, ownerIDs, []string{owner.Id}) {
			t.Fatalf("unexpected %s %v", permission, ownerIDs)
		}
		if got := ownerIDsOf(t, f, d); !slices.Equal(got, []string{owner.Id}) {
			t.Fatalf("unexpected ownerIds %v", got)
		}
	})

	t.Run("should allow a user to make themselves an owner", func(t *testing.T) {
		admin := f.buildUser(t, nil, "admin")
		d := f.buildDocument(t, f.buildUser(t, f.teamOf(t, admin), ""), nil)
		permission, ownerIDs := addUser(t, admin, map[string]any{"id": d.Id, "userId": admin.Id, "owner": true}, http.StatusOK)
		if permission != "admin" || !jsonEqual(t, ownerIDs, []string{admin.Id}) {
			t.Fatalf("unexpected %s %v", permission, ownerIDs)
		}
	})

	t.Run("should allow an owner to stop being an owner and keep their access", func(t *testing.T) {
		admin := f.buildUser(t, nil, "admin")
		d := f.buildDocument(t, f.buildUser(t, f.teamOf(t, admin), ""), map[string]any{"ownerIds": []string{admin.Id}})
		f.documentMembership(t, d, admin, admin, "admin")
		permission, ownerIDs := addUser(t, admin, map[string]any{"id": d.Id, "userId": admin.Id, "permission": "admin", "owner": false}, http.StatusOK)
		if permission != "admin" || len(ownerIDs) != 0 {
			t.Fatalf("unexpected %s %v", permission, ownerIDs)
		}
	})

	t.Run("should not allow a user to change their own access", func(t *testing.T) {
		user := f.buildUser(t, nil, "admin")
		d := f.buildDocument(t, f.buildUser(t, f.teamOf(t, user), ""), nil)
		f.documentMembership(t, d, user, user, "read_write")
		f.as(t, user).Post("/api/documents.add_user", map[string]any{"id": d.Id, "userId": user.Id, "permission": "admin", "owner": false}).Expect(t, http.StatusOK)
		m, err := f.app.FindFirstRecordByFilter("user_permissions", "documentId = {:d} && userId = {:u}", dbx.Params{"d": d.Id, "u": user.Id})
		if err != nil || m.GetString("permission") != "read_write" {
			t.Fatalf("unexpected membership %v %v", m, err)
		}
	})

	t.Run("should not add more than the maximum owners", func(t *testing.T) {
		admin := f.buildUser(t, nil, "admin")
		team := f.teamOf(t, admin)
		owner := f.buildUser(t, team, "")
		var owners []string
		for range collections.MaxOwners {
			owners = append(owners, f.buildUser(t, team, "").Id)
		}
		d := f.buildDocument(t, admin, map[string]any{"ownerIds": owners})
		f.as(t, admin).Post("/api/documents.add_user", map[string]any{"id": d.Id, "userId": owner.Id, "owner": true}).Expect(t, http.StatusBadRequest)
		if got := ownerIDsOf(t, f, d); len(got) != collections.MaxOwners {
			t.Fatalf("unexpected ownerIds %v", got)
		}
	})

	t.Run("should require the manage permission for owners", func(t *testing.T) {
		admin := f.buildUser(t, nil, "admin")
		owner := f.buildUser(t, f.teamOf(t, admin), "")
		d := f.buildDocument(t, admin, nil)
		f.as(t, admin).Post("/api/documents.add_user", map[string]any{"id": d.Id, "userId": owner.Id, "owner": true, "permission": "read"}).Expect(t, http.StatusBadRequest)
	})

	t.Run("should not add a guest as an owner with documents.add_user", func(t *testing.T) {
		admin := f.buildUser(t, nil, "admin")
		guest := f.buildUser(t, f.teamOf(t, admin), "guest")
		d := f.buildDocument(t, admin, nil)
		f.as(t, admin).Post("/api/documents.add_user", map[string]any{"id": d.Id, "userId": guest.Id, "owner": true}).Expect(t, http.StatusBadRequest)
		if n := f.count(t, "user_permissions", dbx.HashExp{"documentId": d.Id}); n != 0 {
			t.Fatalf("expected no memberships, got %d", n)
		}
	})

	for _, tc := range []struct {
		name   string
		params map[string]any
	}{
		{"a lower permission", map[string]any{"permission": "read_write"}},
		{"owner set to false", map[string]any{"permission": "admin", "owner": false}},
	} {
		t.Run("should remove an owner when documents.add_user is called with "+tc.name, func(t *testing.T) {
			admin := f.buildUser(t, nil, "admin")
			owner := f.buildUser(t, f.teamOf(t, admin), "")
			d := f.buildDocument(t, admin, map[string]any{"ownerIds": []string{owner.Id}})
			f.documentMembership(t, d, owner, admin, "admin")
			body := map[string]any{"id": d.Id, "userId": owner.Id}
			for k, v := range tc.params {
				body[k] = v
			}
			permission, ownerIDs := addUser(t, admin, body, http.StatusOK)
			if permission != tc.params["permission"] || len(ownerIDs) != 0 {
				t.Fatalf("unexpected %s %v", permission, ownerIDs)
			}
			if got := ownerIDsOf(t, f, d); len(got) != 0 {
				t.Fatalf("unexpected ownerIds %v", got)
			}
			if got := f.ownerEvents(t, d.Id, "documents.remove_owner"); !slices.Equal(got, [][2]string{{"documents.remove_owner", owner.Id}}) {
				t.Fatalf("unexpected events %v", got)
			}
		})
	}

	t.Run("should remove an owner when their access is removed", func(t *testing.T) {
		admin := f.buildUser(t, nil, "admin")
		team := f.teamOf(t, admin)
		owner, other := f.buildUser(t, team, ""), f.buildUser(t, team, "")
		d := f.buildDocument(t, admin, map[string]any{"ownerIds": []string{owner.Id, other.Id}})
		f.documentMembership(t, d, owner, admin, "admin")
		f.as(t, admin).Post("/api/documents.remove_user", map[string]any{"id": d.Id, "userId": owner.Id}).Expect(t, http.StatusOK)
		if got := ownerIDsOf(t, f, d); !slices.Equal(got, []string{other.Id}) {
			t.Fatalf("unexpected ownerIds %v", got)
		}
	})

	t.Run("should filter documents by owner", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		owner := f.buildUser(t, f.teamOf(t, user), "")
		owned := f.buildDocument(t, user, map[string]any{"title": "Ownership handbook", "ownerIds": []string{owner.Id}})
		f.buildDocument(t, user, map[string]any{"title": "Ownership notes"})
		filters := []any{map[string]any{"field": "ownerIds", "operator": "eq", "value": owner.Id}}

		client := f.as(t, user)
		if got := listIDs(client.Post("/api/documents.list", map[string]any{"filters": filters}).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{owned.Id}) {
			t.Fatalf("unexpected list %v", got)
		}
		var found []string
		for _, r := range client.Post("/api/documents.search", map[string]any{"query": "ownership", "filters": filters}).Expect(t, http.StatusOK).List() {
			found = append(found, r["document"].(map[string]any)["id"].(string))
		}
		if !slices.Equal(found, []string{owned.Id}) {
			t.Fatalf("unexpected search %v", found)
		}
	})

	t.Run("should reject unsupported operators for the owner filter", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.as(t, user).Post("/api/documents.list", map[string]any{
			"filters": []any{map[string]any{"field": "ownerIds", "operator": "neq", "value": user.Id}},
		}).Expect(t, http.StatusBadRequest)
	})
}
