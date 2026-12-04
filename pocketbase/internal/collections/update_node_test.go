package collections_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// TestNodeUpdate ports describe("#collections.update").
func TestNodeUpdate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	update := func(t *testing.T, user *core.Record, body map[string]any) map[string]any {
		t.Helper()
		return e.as(t, user).Post("/api/collections.update", body).Expect(t, http.StatusOK).Data()
	}

	t.Run("should not add a membership when permission is omitted", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, e.teamOf(t, admin), nil, nil)
		update(t, admin, map[string]any{"id": c.Id, "name": "Renamed"})
		if e.membership(t, c.Id, admin) != nil {
			t.Fatal("expected no membership for the admin")
		}
	})

	for _, role := range []string{"admin", "manager"} {
		t.Run(fmt.Sprintf("deprecatedReason should let a collection %s save a reason without changing archive attribution", role), func(t *testing.T) {
			owner := e.user(t, nil, "member")
			editor := owner
			if role == "admin" {
				editor = e.user(t, e.teamOf(t, owner), "admin")
			}
			c := e.collection(t, nil, owner, archived(nil))
			c = e.reload(t, c)
			res := e.as(t, editor).Post("/api/collections.update", map[string]any{"id": c.Id, "deprecatedReason": "  Replaced by the new collection.  "}).Expect(t, http.StatusOK)
			data := res.Data()
			if data["deprecatedReason"] != "Replaced by the new collection." || archivedByID(data) != owner.Id {
				t.Fatalf("updated %v", data)
			}
			if data["archivedAt"] != c.GetDateTime("archivedAt").Time().UTC().Format("2006-01-02T15:04:05.000Z") ||
				data["updatedAt"] != c.GetDateTime("updatedAt").Time().UTC().Format("2006-01-02T15:04:05.000Z") {
				t.Fatalf("expected archivedAt %v and updatedAt %v to be kept, got %v and %v",
					c.GetDateTime("archivedAt"), c.GetDateTime("updatedAt"), data["archivedAt"], data["updatedAt"])
			}
			if !truthy(abilities(t, res, 0)["updateDeprecatedReason"]) {
				t.Fatalf("policies %v", res.JSON["policies"])
			}
			if got := e.reload(t, c).GetString("deprecatedReason"); got != "Replaced by the new collection." {
				t.Fatalf("stored reason %q", got)
			}
		})
	}

	for _, value := range []any{nil, "", "   "} {
		label, _ := json.Marshal(value)
		t.Run("deprecatedReason should clear the reason with "+string(label), func(t *testing.T) {
			user := e.user(t, nil, "member")
			c := e.collection(t, nil, user, archived(map[string]any{"deprecatedReason": "Outdated"}))
			update(t, user, map[string]any{"id": c.Id, "deprecatedReason": value})
			if got := e.reload(t, c).GetString("deprecatedReason"); got != "" {
				t.Fatalf("stored reason %q", got)
			}
		})
	}

	for _, role := range []string{"member", "viewer", "other team"} {
		t.Run(fmt.Sprintf("deprecatedReason should deny edits by a %s without collection management access", role), func(t *testing.T) {
			owner := e.user(t, nil, "member")
			var editor *core.Record
			switch role {
			case "viewer":
				editor = e.user(t, e.teamOf(t, owner), "viewer")
			case "other team":
				editor = e.user(t, nil, "member")
			default:
				editor = e.user(t, e.teamOf(t, owner), "member")
			}
			c := e.collection(t, nil, owner, archived(map[string]any{"deprecatedReason": "Outdated"}))
			e.as(t, editor).Post("/api/collections.update", map[string]any{"id": c.Id, "deprecatedReason": "Changed"}).Expect(t, http.StatusForbidden)
			if got := e.reload(t, c).GetString("deprecatedReason"); got != "Outdated" {
				t.Fatalf("stored reason %q", got)
			}
		})
	}

	t.Run("deprecatedReason should show the reason to readers", func(t *testing.T) {
		owner := e.user(t, nil, "member")
		reader := e.user(t, e.teamOf(t, owner), "viewer")
		c := e.collection(t, nil, owner, archived(map[string]any{"deprecatedReason": "Outdated"}))
		res := e.as(t, reader).Post("/api/collections.info", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)
		if res.Data()["deprecatedReason"] != "Outdated" || truthy(abilities(t, res, 0)["updateDeprecatedReason"]) {
			t.Fatalf("info %v with %v", res.Data(), res.JSON["policies"])
		}
	})

	for _, fields := range []map[string]any{{"name": "Changed"}, {"description": "Changed"}, {"permission": nil}} {
		label, _ := json.Marshal(fields)
		t.Run("deprecatedReason should reject updates to other fields with a reason: "+string(label), func(t *testing.T) {
			user := e.user(t, nil, "member")
			c := e.collection(t, nil, user, archived(nil))
			body := with(map[string]any{"id": c.Id, "deprecatedReason": "Outdated"}, fields)
			e.as(t, user).Post("/api/collections.update", body).Expect(t, http.StatusForbidden)
			if got := e.reload(t, c).GetString("deprecatedReason"); got != "" {
				t.Fatalf("stored reason %q", got)
			}
		})
	}

	for _, status := range []string{"active", "deleted"} {
		t.Run(fmt.Sprintf("deprecatedReason should reject a reason on an %s collection", status), func(t *testing.T) {
			user := e.user(t, nil, "member")
			data := map[string]any{}
			if status == "deleted" {
				data["deletedAt"] = "2024-01-01 00:00:00.000Z"
			}
			c := e.collection(t, nil, user, data)
			e.as(t, user).Post("/api/collections.update", map[string]any{"id": c.Id, "deprecatedReason": "Outdated"}).Expect(t, http.StatusForbidden)
		})
	}

	t.Run("deprecatedReason should validate the reason length", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, archived(nil))
		e.as(t, user).Post("/api/collections.update", map[string]any{"id": c.Id, "deprecatedReason": tooLongReason}).
			Expect(t, http.StatusBadRequest)
	})

	t.Run("should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.update")
	})

	t.Run("should require authorization", func(t *testing.T) {
		c := e.collection(t, nil, nil, nil)
		e.as(t, e.user(t, nil, "member")).Post("/api/collections.update", map[string]any{"id": c.Id, "name": "Test"}).Expect(t, http.StatusForbidden)
	})

	t.Run("allows editing non-private collection", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, e.teamOf(t, admin), nil, nil)
		res := e.as(t, admin).Post("/api/collections.update", map[string]any{"id": c.Id, "name": "Test"}).Expect(t, http.StatusOK)
		if res.Data()["name"] != "Test" {
			t.Fatalf("updated %v", res.JSON)
		}
		expectPolicies(t, res, 1)
	})

	t.Run("allows editing description", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, e.teamOf(t, admin), nil, nil)
		if data := update(t, admin, map[string]any{"id": c.Id, "description": "Test"}); data["description"] != "Test" {
			t.Fatalf("description = %v", data["description"])
		}
		if got := e.reload(t, c); got.GetString("description") != "Test" || got.GetString("content") == "" {
			t.Fatalf("stored description %q and content %q", got.GetString("description"), got.GetString("content"))
		}
	})

	t.Run("replaces rendered content when description is updated post-create", func(t *testing.T) {
		admin := e.as(t, e.user(t, nil, "admin"))
		admin.Header.Set("x-api-version", "3")
		id := admin.Post("/api/collections.create", map[string]any{"name": "Foo", "description": "Original"}).Expect(t, http.StatusOK).Data()["id"]
		admin.Post("/api/collections.update", map[string]any{"id": id, "description": "Replaced"}).Expect(t, http.StatusOK)
		data, _ := json.Marshal(admin.Post("/api/collections.info", map[string]any{"id": id}).Expect(t, http.StatusOK).Data()["data"])
		if !strings.Contains(string(data), "Replaced") || strings.Contains(string(data), "Original") {
			t.Fatalf("content %s", data)
		}
	})

	t.Run("rejects providing both description and data", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, e.teamOf(t, admin), nil, nil)
		e.as(t, admin).Post("/api/collections.update", map[string]any{
			"id": c.Id, "description": "Test",
			"data": testDoc,
		}).Expect(t, http.StatusBadRequest)
	})

	t.Run("allows editing data", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, e.teamOf(t, admin), nil, nil)
		data := update(t, admin, map[string]any{
			"id":   c.Id,
			"data": testDoc,
		})
		if data["description"] != "Test" {
			t.Fatalf("description = %v", data["description"])
		}
	})

	t.Run("allows editing sort", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, e.teamOf(t, admin), nil, nil)
		data := update(t, admin, map[string]any{"id": c.Id, "sort": map[string]any{"field": "index", "direction": "desc"}})
		if sort, _ := data["sort"].(map[string]any); sort["field"] != "index" || sort["direction"] != "desc" {
			t.Fatalf("sort = %v", data["sort"])
		}
	})

	t.Run("allows editing individual fields", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, e.teamOf(t, admin), nil, nil)
		data := update(t, admin, map[string]any{"id": c.Id, "permission": nil})
		if data["permission"] != nil || data["name"] != c.GetString("name") {
			t.Fatalf("updated %v", data)
		}
	})

	t.Run("allows editing from non-private to private collection, and trims whitespace", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, e.teamOf(t, admin), nil, nil)
		res := e.as(t, admin).Post("/api/collections.update", map[string]any{"id": c.Id, "permission": nil, "name": "  Test  "}).Expect(t, http.StatusOK)
		if data := res.Data(); data["name"] != "Test" || data["permission"] != nil {
			t.Fatalf("updated %v", data)
		}
		expectPolicies(t, res, 1, "update")
	})

	t.Run("allows editing from private to non-private collection", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, e.teamOf(t, admin), nil, map[string]any{"permission": ""})
		e.addUser(t, c, admin, "read_write")
		res := e.as(t, admin).Post("/api/collections.update", map[string]any{"id": c.Id, "permission": "read_write", "name": "Test"}).Expect(t, http.StatusOK)
		if data := res.Data(); data["name"] != "Test" || data["permission"] != "read_write" {
			t.Fatalf("updated %v", data)
		}
		expectPolicies(t, res, 1, "update")
	})

	t.Run("allows editing by read-write collection user", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, e.teamOf(t, admin), nil, map[string]any{"permission": ""})
		e.addUser(t, c, admin, "read_write")
		if data := update(t, admin, map[string]any{"id": c.Id, "name": "Test"}); data["name"] != "Test" {
			t.Fatalf("updated %v", data)
		}
	})

	t.Run("allows editing by admin collection group user", func(t *testing.T) {
		user := e.user(t, nil, "member")
		team := e.teamOf(t, user)
		c := e.collection(t, team, nil, map[string]any{"permission": ""})
		e.addGroup(t, c, e.group(t, team, "", user), "admin")
		if data := update(t, user, map[string]any{"id": c.Id, "name": "Test"}); data["name"] != "Test" {
			t.Fatalf("updated %v", data)
		}
	})

	t.Run("does not allow editing by read-only collection user", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, map[string]any{"permission": ""})
		if _, err := e.app.DB().Update("user_permissions", dbx.Params{"permission": "read"}, dbx.HashExp{"outlineCollectionId": c.Id, "userId": user.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
		e.as(t, user).Post("/api/collections.update", map[string]any{"id": c.Id, "name": "Test"}).Expect(t, http.StatusForbidden)
	})

	// Not a Node case: templateManagement is .optional(), which refuses null.
	t.Run("does not allow a null templateManagement", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, e.teamOf(t, admin), nil, nil)
		e.as(t, admin).Post("/api/collections.update", map[string]any{"id": c.Id, "templateManagement": nil}).
			ExpectError(t, http.StatusBadRequest, `templateManagement: Invalid option: expected one of "admin"|"read_write"`)
	})

	for name, sort := range map[string]map[string]any{
		"does not allow setting unknown sort fields":     {"field": "blah", "direction": "desc"},
		"does not allow setting unknown sort directions": {"field": "title", "direction": "blah"},
	} {
		t.Run(name, func(t *testing.T) {
			admin := e.user(t, nil, "admin")
			c := e.collection(t, e.teamOf(t, admin), nil, nil)
			e.as(t, admin).Post("/api/collections.update", map[string]any{"id": c.Id, "sort": sort}).Expect(t, http.StatusBadRequest)
		})
	}
}

// TestNodeCollectionOwners ports describe("collection owners"). Its last
// case, "should filter documents by collection owner", is documents.list's
// and is left to its tests.
func TestNodeCollectionOwners(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	addUser := func(t *testing.T, admin *core.Record, body map[string]any) map[string]any {
		t.Helper()
		return e.as(t, admin).Post("/api/collections.add_user", body).Expect(t, http.StatusOK).Data()
	}
	ownerIDs := func(t *testing.T, data map[string]any) []string {
		t.Helper()
		raw, ok := data["ownerIds"].([]any)
		if !ok {
			t.Fatalf("ownerIds %v", data["ownerIds"])
		}
		out := make([]string, len(raw))
		for i, id := range raw {
			out[i], _ = id.(string)
		}
		return out
	}

	t.Run("should set owners when creating a collection", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		owner := e.user(t, e.teamOf(t, admin), "member")
		data := e.as(t, admin).Post("/api/collections.create", map[string]any{"name": "Owned", "ownerIds": []string{owner.Id, owner.Id}}).Expect(t, http.StatusOK).Data()
		if got := ownerIDs(t, data); !slices.Equal(got, []string{owner.Id}) {
			t.Fatalf("ownerIds = %v", got)
		}
		id, _ := data["id"].(string)
		if m := e.membership(t, id, owner); m == nil || m.GetString("permission") != "admin" {
			t.Fatalf("owner membership %v", m)
		}
		if got := e.ownerEvents(t, id); !slices.Equal(got, [][2]string{{"collections.add_owner", owner.Id}}) {
			t.Fatalf("owner events %v", got)
		}
	})

	t.Run("should change owners with collections.update", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		owner := e.user(t, e.teamOf(t, admin), "member")
		other := e.user(t, e.teamOf(t, admin), "member")
		c := e.collection(t, nil, admin, map[string]any{"ownerIds": []string{owner.Id}})
		res := e.as(t, admin).Post("/api/collections.update", map[string]any{"id": c.Id, "ownerIds": []string{other.Id}}).Expect(t, http.StatusOK)
		if got := ownerIDs(t, res.Data()); !slices.Equal(got, []string{other.Id}) || abilities(t, res, 0)["manageOwners"] != true {
			t.Fatalf("ownerIds %v with %v", got, res.JSON["policies"])
		}
		if got := e.reload(t, c).GetStringSlice("ownerIds"); !slices.Equal(got, []string{other.Id}) {
			t.Fatalf("stored ownerIds %v", got)
		}
		if m := e.membership(t, c.Id, other); m == nil || m.GetString("permission") != "admin" {
			t.Fatalf("owner membership %v", m)
		}
	})

	t.Run("should not allow owners on a personal collection", func(t *testing.T) {
		user := e.user(t, nil, "member")
		other := e.user(t, e.teamOf(t, user), "member")
		c := e.personal(t, user)
		e.as(t, user).Post("/api/collections.update", map[string]any{"id": c.Id, "ownerIds": []string{other.Id}}).Expect(t, http.StatusForbidden)
	})

	t.Run("should not allow a guest to be an owner", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		guest := e.user(t, e.teamOf(t, admin), "guest")
		c := e.collection(t, nil, admin, nil)
		e.as(t, admin).Post("/api/collections.add_user", map[string]any{"id": c.Id, "userId": guest.Id, "owner": true}).Expect(t, http.StatusBadRequest)
		if e.membership(t, c.Id, guest) != nil {
			t.Fatal("expected no membership for the guest")
		}
	})

	t.Run("should add an owner with collections.add_user", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		owner := e.user(t, e.teamOf(t, admin), "member")
		c := e.collection(t, nil, admin, nil)
		data := addUser(t, admin, map[string]any{"id": c.Id, "userId": owner.Id, "owner": true})
		if first(t, data["memberships"])["permission"] != "admin" || !slices.Equal(ownerIDs(t, first(t, data["collections"])), []string{owner.Id}) {
			t.Fatalf("added %v", data)
		}
	})

	t.Run("should allow a user to add themselves as an owner", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, e.teamOf(t, admin), nil, nil)
		data := addUser(t, admin, map[string]any{"id": c.Id, "userId": admin.Id, "owner": true})
		if first(t, data["memberships"])["permission"] != "admin" || !slices.Equal(ownerIDs(t, first(t, data["collections"])), []string{admin.Id}) {
			t.Fatalf("added %v", data)
		}
	})

	for name, params := range map[string]map[string]any{
		"a lower permission": {"permission": "read_write"},
		"owner set to false": {"permission": "admin", "owner": false},
	} {
		t.Run("should remove an owner when collections.add_user is called with "+name, func(t *testing.T) {
			admin := e.user(t, nil, "admin")
			owner := e.user(t, e.teamOf(t, admin), "member")
			c := e.collection(t, nil, admin, map[string]any{"ownerIds": []string{owner.Id}})
			e.addUser(t, c, owner, "admin")
			body := with(map[string]any{"id": c.Id, "userId": owner.Id}, params)
			data := addUser(t, admin, body)
			if got := ownerIDs(t, first(t, data["collections"])); len(got) != 0 {
				t.Fatalf("presented ownerIds %v", got)
			}
			if got := e.reload(t, c).GetStringSlice("ownerIds"); len(got) != 0 {
				t.Fatalf("stored ownerIds %v", got)
			}
		})
	}

	t.Run("should remove an owner when their access is removed", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		owner := e.user(t, e.teamOf(t, admin), "member")
		c := e.collection(t, nil, admin, map[string]any{"ownerIds": []string{owner.Id}})
		e.addUser(t, c, owner, "admin")
		e.as(t, admin).Post("/api/collections.remove_user", map[string]any{"id": c.Id, "userId": owner.Id}).Expect(t, http.StatusOK)
		if got := e.reload(t, c).GetStringSlice("ownerIds"); len(got) != 0 {
			t.Fatalf("stored ownerIds %v", got)
		}
	})
}

// TestNodePersonalCollections ports describe("personal collections") and
// the collections.list part of describe("personal collection lists"): the
// documents, search, relationships and MCP lists of that block belong to
// their own endpoints' tests.
func TestNodePersonalCollections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	t.Run("should not list the personal collection of another user", func(t *testing.T) {
		team := e.team(t, nil)
		owner := e.user(t, team, "member")
		admin := e.user(t, team, "admin")
		personal := e.personal(t, owner)
		own := e.personal(t, admin)
		for _, body := range []map[string]any{{}, {"includeListOnly": true}} {
			got := ids(e.as(t, admin).Post("/api/collections.list", body).Expect(t, http.StatusOK).List())
			if slices.Contains(got, personal.Id) || !slices.Contains(got, own.Id) {
				t.Fatalf("%v listed %v", body, got)
			}
		}
		if got := ids(e.as(t, owner).Post("/api/collections.list", nil).Expect(t, http.StatusOK).List()); !slices.Equal(got, []string{personal.Id}) {
			t.Fatalf("owner listed %v", got)
		}
	})

	t.Run("should not return the personal collection of another user", func(t *testing.T) {
		team := e.team(t, nil)
		owner := e.user(t, team, "member")
		admin := e.as(t, e.user(t, team, "admin"))
		personal := e.personal(t, owner)
		for _, route := range []string{
			"collections.info", "collections.memberships", "collections.group_memberships", "collections.export",
			"collections.update", "collections.archive", "collections.delete",
		} {
			if res := admin.Post("/api/"+route, map[string]any{"id": personal.Id}); res.Code != http.StatusForbidden {
				t.Errorf("%s: status %d", route, res.Code)
			}
		}
	})

	t.Run("should not allow membership changes", func(t *testing.T) {
		team := e.team(t, nil)
		owner := e.user(t, team, "member")
		member := e.user(t, team, "member")
		g := e.group(t, team, "")
		personal := e.personal(t, owner)
		client := e.as(t, owner)
		client.Post("/api/collections.add_user", map[string]any{"id": personal.Id, "userId": member.Id}).Expect(t, http.StatusForbidden)
		client.Post("/api/collections.add_group", map[string]any{"id": personal.Id, "groupId": g.Id}).Expect(t, http.StatusForbidden)
		client.Post("/api/collections.remove_user", map[string]any{"id": personal.Id, "userId": owner.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should not allow the owner to make it public or rename it", func(t *testing.T) {
		owner := e.user(t, nil, "member")
		personal := e.personal(t, owner)
		client := e.as(t, owner)
		client.Post("/api/collections.update", map[string]any{"id": personal.Id, "permission": "read_write"}).Expect(t, http.StatusBadRequest)
		client.Post("/api/collections.update", map[string]any{"id": personal.Id, "name": "Notes"}).Expect(t, http.StatusBadRequest)
		client.Post("/api/collections.update", map[string]any{"id": personal.Id, "sort": map[string]any{"field": "index", "direction": "asc"}}).Expect(t, http.StatusOK)
	})

	t.Run("should not allow the owner to archive, delete or duplicate it", func(t *testing.T) {
		owner := e.user(t, nil, "member")
		personal := e.personal(t, owner)
		client := e.as(t, owner)
		for _, route := range []string{"collections.archive", "collections.delete", "collections.duplicate"} {
			if res := client.Post("/api/"+route, map[string]any{"id": personal.Id}); res.Code != http.StatusForbidden {
				t.Errorf("%s: status %d", route, res.Code)
			}
		}
	})

	t.Run("personal collection lists only list what each user can read", func(t *testing.T) {
		team := e.team(t, nil)
		owner := e.user(t, team, "member")
		users := map[string]*core.Record{
			"owner":        owner,
			"collaborator": e.user(t, team, "member"),
			"member":       e.user(t, team, "member"),
			"admin":        e.user(t, team, "admin"),
		}
		personal := e.personal(t, owner)

		// The collaborator reads a document of the personal collection, and
		// its nested document, through a membership on the root document.
		root := testutil.Document(t, e.app, personal, owner, "Root", nil)
		testutil.Document(t, e.app, personal, owner, "Nested", map[string]any{"parentDocumentId": root.Id})
		testutil.Save(t, e.app, "user_permissions", map[string]any{
			"documentId": root.Id, "userId": users["collaborator"].Id, "permission": "read", "createdById": owner.Id,
		})
		e.collection(t, team, owner, nil)
		for key, user := range users {
			for _, body := range []map[string]any{{}, {"includeListOnly": true}} {
				got := ids(e.as(t, user).Post("/api/collections.list", body).Expect(t, http.StatusOK).List())
				if slices.Contains(got, personal.Id) != (key == "owner") {
					t.Errorf("%s with %v listed %v", key, body, got)
				}
			}
		}
	})
}
