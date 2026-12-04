package collections_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// TestNodeInfo ports describe("#collections.info").
func TestNodeInfo(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	t.Run("should return archivedBy for archived collections", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, archived(map[string]any{"archivedById": user.Id}))
		data := e.as(t, user).Post("/api/collections.info", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data()
		if archivedByID(data) != user.Id {
			t.Fatalf("archivedBy = %v", data["archivedBy"])
		}
	})

	t.Run("should return collection", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, nil)
		if data := e.as(t, user).Post("/api/collections.info", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data(); data["id"] != c.Id {
			t.Fatalf("info returned %v", data["id"])
		}
	})

	t.Run("should work when passing urlId to id parameter", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, nil)
		data := e.as(t, user).Post("/api/collections.info", map[string]any{"id": "any-slug-" + c.GetString("urlId")}).Expect(t, http.StatusOK).Data()
		if data["id"] != c.Id || data["urlId"] != c.GetString("urlId") {
			t.Fatalf("info returned %v", data)
		}
	})

	t.Run("should require user member of collection", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, map[string]any{"permission": ""})
		if _, err := e.app.DB().Delete("user_permissions", dbx.HashExp{"outlineCollectionId": c.Id, "userId": user.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
		e.as(t, user).Post("/api/collections.info", map[string]any{"id": c.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should allow user member of collection", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, e.teamOf(t, user), nil, map[string]any{"permission": ""})
		e.addUser(t, c, user, "read")
		if data := e.as(t, user).Post("/api/collections.info", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data(); data["id"] != c.Id {
			t.Fatalf("info returned %v", data["id"])
		}
	})

	t.Run("should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.info")
	})

	t.Run("should require authorization", func(t *testing.T) {
		c := e.collection(t, nil, nil, nil)
		e.as(t, e.user(t, nil, "member")).Post("/api/collections.info", map[string]any{"id": c.Id}).Expect(t, http.StatusForbidden)
	})
}

// TestNodeCreate ports describe("#collections.create").
func TestNodeCreate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	t.Run("should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.create")
	})

	t.Run("should create collection", func(t *testing.T) {
		res := e.as(t, e.user(t, nil, "member")).Post("/api/collections.create", map[string]any{"name": "Test"}).Expect(t, http.StatusOK)
		data := res.Data()
		sort, _ := data["sort"].(map[string]any)
		if !truthy(data["id"]) || data["name"] != "Test" || sort["field"] != "index" || sort["direction"] != "asc" || data["permission"] != nil {
			t.Fatalf("created %v", data)
		}
		expectPolicies(t, res, 1, "read")
	})

	t.Run("should error when index is invalid", func(t *testing.T) {
		e.as(t, e.user(t, nil, "member")).Post("/api/collections.create", map[string]any{"name": "Test", "index": "يونيكود"}).Expect(t, http.StatusBadRequest)
	})

	t.Run("rejects providing both description and data", func(t *testing.T) {
		e.as(t, e.user(t, nil, "member")).Post("/api/collections.create", map[string]any{
			"name": "Test", "description": "Test",
			"data": testDoc,
		}).Expect(t, http.StatusBadRequest)
	})

	// Not a Node case: templateManagement's prefault only replaces a missing
	// value, so null is refused.
	t.Run("should not allow a null templateManagement", func(t *testing.T) {
		e.as(t, e.user(t, nil, "member")).Post("/api/collections.create", map[string]any{"name": "Test", "templateManagement": nil}).
			ExpectError(t, http.StatusBadRequest, `templateManagement: Invalid option: expected one of "admin"|"read_write"`)
	})

	t.Run("should allow setting sharing to false", func(t *testing.T) {
		data := e.as(t, e.user(t, nil, "member")).Post("/api/collections.create", map[string]any{"name": "Test", "sharing": false}).Expect(t, http.StatusOK).Data()
		if !truthy(data["id"]) || data["sharing"] != false {
			t.Fatalf("created %v", data)
		}
	})

	t.Run("should return correct policies with private collection", func(t *testing.T) {
		res := e.as(t, e.user(t, nil, "member")).Post("/api/collections.create", map[string]any{"name": "Test", "permission": nil}).Expect(t, http.StatusOK)
		if res.Data()["permission"] != nil {
			t.Fatalf("created %v", res.Data())
		}
		expectPolicies(t, res, 1, "read")
	})

	t.Run("should ensure unique index across the team", func(t *testing.T) {
		team := e.team(t, nil)
		a := e.as(t, e.user(t, team, "admin")).Post("/api/collections.create", map[string]any{"name": "Test A"}).Expect(t, http.StatusOK).Data()
		b := e.as(t, e.user(t, team, "admin")).Post("/api/collections.create", map[string]any{"name": "Test B"}).Expect(t, http.StatusOK).Data()
		if a["index"] == b["index"] {
			t.Fatalf("both collections have index %v", a["index"])
		}
	})

	t.Run("if index collision, should updated index of other collection", func(t *testing.T) {
		client := e.as(t, e.user(t, nil, "member"))
		client.Post("/api/collections.create", map[string]any{"name": "A", "sharing": false, "index": "a"}).Expect(t, http.StatusOK)
		data := client.Post("/api/collections.create", map[string]any{"name": "C", "sharing": false, "index": "a"}).Expect(t, http.StatusOK).Data()
		if data["index"] != "p" {
			t.Fatalf("index = %v, want p", data["index"])
		}
	})

	t.Run("if index collision with an extra collection, should updated index of other collection", func(t *testing.T) {
		client := e.as(t, e.user(t, nil, "member"))
		client.Post("/api/collections.create", map[string]any{"name": "A", "sharing": false, "index": "a"}).Expect(t, http.StatusOK)
		client.Post("/api/collections.create", map[string]any{"name": "B", "sharing": false, "index": "b"}).Expect(t, http.StatusOK)
		data := client.Post("/api/collections.create", map[string]any{"name": "C", "sharing": false, "index": "a"}).Expect(t, http.StatusOK).Data()
		if data["index"] != "aP" {
			t.Fatalf("index = %v, want aP", data["index"])
		}
	})
}

// TestNodeDuplicate ports describe("#collections.duplicate").
func TestNodeDuplicate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	t.Run("should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.duplicate")
	})

	t.Run("should duplicate collection with properties", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, map[string]any{"icon": "flame", "color": "#FF0000", "sharing": false})
		res := e.as(t, user).Post("/api/collections.duplicate", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)
		data := res.Data()
		if data["id"] == c.Id || data["name"] != c.GetString("name") || data["icon"] != "flame" || data["color"] != "#FF0000" ||
			data["sharing"] != false || data["permission"] != c.GetString("permission") {
			t.Fatalf("duplicated %v", data)
		}
		expectPolicies(t, res, 1, "read")
	})

	t.Run("should allow overriding the name", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, nil)
		data := e.as(t, user).Post("/api/collections.duplicate", map[string]any{"id": c.Id, "name": "Copied collection"}).Expect(t, http.StatusOK).Data()
		if data["name"] != "Copied collection" {
			t.Fatalf("name = %v", data["name"])
		}
	})

	t.Run("should schedule documents in the collection to be duplicated", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, nil)
		data := e.as(t, user).Post("/api/collections.duplicate", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data()
		id, _ := data["id"].(string)
		want := collections.DuplicateDocumentsProps{CollectionID: id, OriginalCollectionID: c.Id, ActorID: user.Id}
		if !slices.ContainsFunc(e.jobs.Named(collections.DuplicateDocumentsTask), func(p any) bool {
			got, _ := p.(collections.DuplicateDocumentsProps)
			got.IP = ""
			return got == want
		}) {
			t.Fatalf("expected %+v to be scheduled, got %v", want, e.jobs.Named(collections.DuplicateDocumentsTask))
		}
	})

	t.Run("should require read permission on a private collection", func(t *testing.T) {
		owner := e.user(t, nil, "member")
		c := e.collection(t, nil, owner, map[string]any{"permission": ""})
		user := e.user(t, e.teamOf(t, owner), "member")
		e.as(t, user).Post("/api/collections.duplicate", map[string]any{"id": c.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should not allow members when collection creation is restricted", func(t *testing.T) {
		team := e.team(t, map[string]any{"memberCollectionCreate": false})
		user := e.user(t, team, "member")
		c := e.collection(t, team, user, nil)
		e.as(t, user).Post("/api/collections.duplicate", map[string]any{"id": c.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should not allow duplicating an archived collection", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, archived(nil))
		e.as(t, user).Post("/api/collections.duplicate", map[string]any{"id": c.Id}).Expect(t, http.StatusForbidden)
	})
}

// TestNodeImport ports describe("#collections.import").
func TestNodeImport(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	t.Run("should error if no attachmentId is passed", func(t *testing.T) {
		e.as(t, e.user(t, nil, "member")).Post("/api/collections.import", nil).Expect(t, http.StatusBadRequest)
	})

	t.Run("should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.import")
	})
}

// TestNodeMove ports describe("#collections.move").
func TestNodeMove(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	t.Run("should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.move")
	})

	t.Run("should require authorization", func(t *testing.T) {
		c := e.collection(t, nil, nil, nil)
		e.as(t, e.user(t, nil, "member")).Post("/api/collections.move", map[string]any{"id": c.Id, "index": "P"}).Expect(t, http.StatusForbidden)
	})

	// Node's move schema has no icon, so it is ignored.
	for name, icon := range map[string]string{"should return success": "flame", "should allow setting an emoji as icon": "😁"} {
		t.Run(name, func(t *testing.T) {
			team := e.team(t, nil)
			admin := e.user(t, team, "admin")
			c := e.collection(t, team, nil, nil)
			res := e.as(t, admin).Post("/api/collections.move", map[string]any{"id": c.Id, "index": "P", "icon": icon}).Expect(t, http.StatusOK)
			if res.JSON["success"] != true {
				t.Fatalf("unexpected body %v", res.JSON)
			}
		})
	}

	t.Run("should return error when icon is not valid", func(t *testing.T) {
		team := e.team(t, nil)
		c := e.collection(t, team, nil, nil)
		e.as(t, e.user(t, team, "admin")).Post("/api/collections.move", map[string]any{"id": c.Id, "icon": "nonsRence"}).Expect(t, http.StatusBadRequest)
	})

	t.Run("should return error when index is not valid", func(t *testing.T) {
		team := e.team(t, nil)
		c := e.collection(t, team, nil, nil)
		e.as(t, e.user(t, team, "admin")).Post("/api/collections.move", map[string]any{"id": c.Id, "index": "يونيكود"}).Expect(t, http.StatusBadRequest)
	})

	t.Run("if index collision occurs, should updated index of other collection", func(t *testing.T) {
		team := e.team(t, nil)
		user := e.user(t, team, "member")
		admin := e.user(t, team, "admin")
		c := e.collection(t, team, user, nil)
		e.as(t, user).Post("/api/collections.create", map[string]any{"name": "Test", "sharing": false, "index": "Q"}).Expect(t, http.StatusOK)
		res := e.as(t, admin).Post("/api/collections.move", map[string]any{"id": c.Id, "index": "Q"}).Expect(t, http.StatusOK)
		if res.JSON["success"] != true || res.Data()["index"] != "h" {
			t.Fatalf("unexpected body %v", res.JSON)
		}
	})

	t.Run("if index collision with an extra collection, should updated index of other collection", func(t *testing.T) {
		team := e.team(t, nil)
		admin := e.user(t, team, "admin")
		user := e.as(t, e.user(t, team, "member"))
		var last map[string]any
		for _, name := range []string{"a", "b", "c"} {
			last = user.Post("/api/collections.create", map[string]any{"name": strings.ToUpper(name), "sharing": false, "index": name}).Expect(t, http.StatusOK).Data()
		}
		res := e.as(t, admin).Post("/api/collections.move", map[string]any{"id": last["id"], "index": "a"}).Expect(t, http.StatusOK)
		if res.JSON["success"] != true || res.Data()["index"] != "aP" {
			t.Fatalf("unexpected body %v", res.JSON)
		}
	})
}

// TestNodeExport ports describe("#collections.export") and
// describe("#collections.export_all").
func TestNodeExport(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	t.Run("should not allow export of private collection not a member", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, e.teamOf(t, user), nil, map[string]any{"permission": ""})
		e.as(t, user).Post("/api/collections.export", map[string]any{"id": c.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should allow export of private collection when the actor is a member", func(t *testing.T) {
		team := e.team(t, nil)
		admin := e.user(t, team, "admin")
		c := e.collection(t, team, nil, map[string]any{"permission": ""})
		e.addUser(t, c, admin, "read_write")
		e.as(t, admin).Post("/api/collections.export", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)
	})

	t.Run("should allow export of private collection when the actor is a group member", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		team := e.teamOf(t, admin)
		c := e.collection(t, team, nil, map[string]any{"permission": ""})
		e.addGroup(t, c, e.group(t, team, "", admin), "read_write")
		e.as(t, admin).Post("/api/collections.export", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)
	})

	t.Run("should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.export")
	})

	t.Run("should return unauthorized if user is not admin", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		user := e.user(t, e.teamOf(t, admin), "member")
		c := e.collection(t, nil, admin, nil)
		e.as(t, user).Post("/api/collections.export", map[string]any{"id": c.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should return file operation associated with export", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		c := e.collection(t, e.teamOf(t, admin), nil, nil)
		data := e.as(t, admin).Post("/api/collections.export", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data()
		op, _ := data["fileOperation"].(map[string]any)
		if !truthy(op["id"]) || op["state"] != "creating" {
			t.Fatalf("file operation %v", op)
		}
	})

	t.Run("export_all should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.export_all")
	})

	t.Run("export_all should require authorization", func(t *testing.T) {
		e.as(t, e.user(t, nil, "member")).Post("/api/collections.export_all", nil).Expect(t, http.StatusForbidden)
	})

	t.Run("export_all should return success", func(t *testing.T) {
		e.as(t, e.user(t, nil, "admin")).Post("/api/collections.export_all", nil).Expect(t, http.StatusOK)
	})
}

// TestNodeDelete ports describe("#collections.delete").
func TestNodeDelete(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	for _, c := range []struct {
		name string
		body map[string]any
		want string
	}{
		{"undefined", nil, "Archived reason"},
		{`"  Replaced by a new guide.  "`, map[string]any{"reason": "  Replaced by a new guide.  "}, "Replaced by a new guide."},
		{"null", map[string]any{"reason": nil}, ""},
		{`"   "`, map[string]any{"reason": "   "}, ""},
	} {
		t.Run("should delete with reason "+c.name, func(t *testing.T) {
			user := e.user(t, nil, "member")
			col := e.collection(t, nil, user, archived(map[string]any{"deprecatedReason": "Archived reason"}))
			e.collection(t, e.teamOf(t, user), nil, nil)
			body := with(map[string]any{"id": col.Id}, c.body)
			e.as(t, user).Post("/api/collections.delete", body).Expect(t, http.StatusOK)
			got := e.reload(t, col)
			if got.GetDateTime("deletedAt").IsZero() || got.GetString("deprecatedReason") != c.want {
				t.Fatalf("deletedAt %v, reason %q", got.Get("deletedAt"), got.GetString("deprecatedReason"))
			}
		})
	}

	t.Run("should reject an oversized reason before delete", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, nil)
		e.as(t, user).Post("/api/collections.delete", map[string]any{"id": c.Id, "reason": tooLongReason}).Expect(t, http.StatusBadRequest)
		if got := e.reload(t, c); !got.GetDateTime("deletedAt").IsZero() || got.GetString("deprecatedReason") != "" {
			t.Fatalf("collection changed: %v", got)
		}
	})

	t.Run("should require authentication", func(t *testing.T) {
		e.expectUnauthenticated(t, "/api/collections.delete")
	})

	t.Run("should require authorization", func(t *testing.T) {
		c := e.collection(t, nil, nil, nil)
		e.as(t, e.user(t, nil, "member")).Post("/api/collections.delete", map[string]any{"id": c.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should not allow deleting last collection", func(t *testing.T) {
		team := e.team(t, nil)
		admin := e.user(t, team, "admin")
		c := e.collection(t, team, nil, nil)
		e.as(t, admin).Post("/api/collections.delete", map[string]any{"id": c.Id, "reason": "No longer needed"}).Expect(t, http.StatusBadRequest)
		if got := e.reload(t, c); !got.GetDateTime("deletedAt").IsZero() || got.GetString("deprecatedReason") != "" {
			t.Fatalf("collection changed: %v", got)
		}
	})

	t.Run("should delete collection", func(t *testing.T) {
		team := e.team(t, nil)
		admin := e.user(t, team, "admin")
		c := e.collection(t, team, nil, nil)
		e.collection(t, team, nil, nil)
		res := e.as(t, admin).Post("/api/collections.delete", map[string]any{"id": c.Id, "reason": "No longer needed"}).Expect(t, http.StatusOK)
		if res.JSON["success"] != true || e.reload(t, c).GetString("deprecatedReason") != "No longer needed" {
			t.Fatalf("unexpected body %v", res.JSON)
		}
	})

	t.Run("should delete published documents", func(t *testing.T) {
		team := e.team(t, nil)
		admin := e.user(t, team, "admin")
		c := e.collection(t, team, nil, nil)
		e.collection(t, team, admin, nil)
		testutil.Document(t, e.app, c, admin, "Archived", map[string]any{"archivedAt": types.NowDateTime()})
		testutil.Document(t, e.app, c, admin, "Published", nil)
		res := e.as(t, admin).Post("/api/collections.delete", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)
		if res.JSON["success"] != true {
			t.Fatalf("unexpected body %v", res.JSON)
		}
		if n := testutil.Count(t, e.app, "documents", dbx.HashExp{"outlineCollectionId": c.Id, "deletedAt": ""}); n != 1 {
			t.Fatalf("expected the archived document to be kept, %d left", n)
		}
	})

	t.Run("allows deleting by admin collection group user", func(t *testing.T) {
		user := e.user(t, nil, "member")
		team := e.teamOf(t, user)
		c := e.collection(t, team, nil, map[string]any{"permission": ""})
		e.collection(t, team, nil, nil)
		e.addGroup(t, c, e.group(t, team, "", user), "admin")
		res := e.as(t, user).Post("/api/collections.delete", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)
		if res.JSON["success"] != true {
			t.Fatalf("unexpected body %v", res.JSON)
		}
	})
}

// TestNodeArchive ports describe("#collections.archive").
func TestNodeArchive(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	for _, c := range []struct {
		name string
		body map[string]any
		want any
	}{
		{"undefined", nil, nil},
		{`"  Replaced by a new guide.  "`, map[string]any{"reason": "  Replaced by a new guide.  "}, "Replaced by a new guide."},
		{"null", map[string]any{"reason": nil}, nil},
		{`"   "`, map[string]any{"reason": "   "}, nil},
	} {
		t.Run("should archive with reason "+c.name, func(t *testing.T) {
			user := e.user(t, nil, "member")
			col := e.collection(t, nil, user, nil)
			body := with(map[string]any{"id": col.Id}, c.body)
			data := e.as(t, user).Post("/api/collections.archive", body).Expect(t, http.StatusOK).Data()
			got := e.reload(t, col)
			want, _ := c.want.(string)
			if got.GetDateTime("archivedAt").IsZero() || got.GetString("deprecatedReason") != want || data["deprecatedReason"] != c.want {
				t.Fatalf("archivedAt %v, reason %q, presented %v", got.Get("archivedAt"), got.GetString("deprecatedReason"), data["deprecatedReason"])
			}
		})
	}

	t.Run("should reject an oversized reason before archive", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, nil)
		e.as(t, user).Post("/api/collections.archive", map[string]any{"id": c.Id, "reason": tooLongReason}).Expect(t, http.StatusBadRequest)
		if got := e.reload(t, c); !got.GetDateTime("archivedAt").IsZero() || got.GetString("deprecatedReason") != "" {
			t.Fatalf("collection changed: %v", got)
		}
	})

	t.Run("should archive collection", func(t *testing.T) {
		team := e.team(t, nil)
		admin := e.user(t, team, "admin")
		c := e.collection(t, team, nil, nil)
		doc := testutil.Document(t, e.app, c, admin, "Doc", nil)
		data := e.as(t, admin).Post("/api/collections.archive", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data()
		if !truthy(data["archivedAt"]) || archivedByID(data) != admin.Id || e.reload(t, c).GetString("archivedById") != admin.Id {
			t.Fatalf("archived %v", data)
		}
		if e.reload(t, doc).GetDateTime("archivedAt").IsZero() {
			t.Fatal("expected the document to be archived")
		}
	})
}

// TestNodeRestore ports describe("#collections.restore").
func TestNodeRestore(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	t.Run("should restore collection", func(t *testing.T) {
		team := e.team(t, nil)
		admin := e.user(t, team, "admin")
		c := e.collection(t, team, nil, nil)
		doc := testutil.Document(t, e.app, c, admin, "Doc", nil)
		client := e.as(t, admin)
		if data := client.Post("/api/collections.archive", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data(); !truthy(data["archivedAt"]) {
			t.Fatalf("archived %v", data)
		}
		testutil.Set(t, e.app, e.reload(t, doc), "deprecatedReason", "Outdated")
		testutil.Set(t, e.app, e.reload(t, c), "deprecatedReason", "Collection is outdated")
		data := client.Post("/api/collections.restore", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data()
		if data["archivedAt"] != nil || data["deprecatedReason"] != nil {
			t.Fatalf("restored %v", data)
		}
		if e.reload(t, doc).GetString("deprecatedReason") != "" || e.reload(t, c).GetString("deprecatedReason") != "" {
			t.Fatal("expected the deprecation reasons to be cleared")
		}
	})

	t.Run("should resolve index collision when restoring", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		team := e.teamOf(t, admin)
		e.collection(t, team, nil, map[string]any{"index": "P"})
		c := e.collection(t, team, nil, archived(map[string]any{"archivedById": admin.Id}))
		if _, err := e.app.DB().Update("collections", dbx.Params{"index": "P"}, dbx.HashExp{"id": c.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
		data := e.as(t, admin).Post("/api/collections.restore", map[string]any{"id": c.Id}).Expect(t, http.StatusOK).Data()
		if data["archivedAt"] != nil || data["index"] == "P" {
			t.Fatalf("restored %v", data)
		}
	})
}
