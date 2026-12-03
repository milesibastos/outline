package collections_test

// These tests port server/models/Collection.test.ts, except its
// documentStructure cases (#addDocumentToStructure, #updateDocument,
// #removeDocument, getDocumentTree), which internal/documents ports with the
// structure code (collection_structure_internal_test.go). Model methods the
// Go server runs inside the endpoints are tested through them.
//
// Not ported, as the Go server has no counterpart:
//   - getDocumentParents: no Node server code calls it.
//   - #findByPk "should not allow a passed where to override the id",
//     "should throw the passed error when rejectOnEmpty is an error",
//     "should throw when rejectOnEmpty is set and the id is not a string"
//     and "should not return documentStructure by default": Find takes no
//     where, error or scope options, and ids are strings.
//   - #setIndex "should ensure only transaction is used for finding the
//     first collection for team": SQLite runs one write transaction at a
//     time, and insert reads the first index inside it.

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

func TestNodeCollectionModel(t *testing.T) {
	e := newEnv(t)

	t.Run("#updateDeprecatedReason should reject a reason when a stale collection has already been restored", func(t *testing.T) {
		user := e.user(t, nil, "member")
		c := e.collection(t, nil, user, archived(nil))
		if _, err := e.app.DB().Update("collections", dbx.Params{"archivedAt": ""}, dbx.HashExp{"id": c.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
		if res := e.as(t, user).Post("/api/collections.update", map[string]any{"id": c.Id, "deprecatedReason": "Outdated"}); res.Code == http.StatusOK {
			t.Fatalf("expected the reason to be refused, got %v", res.JSON)
		}
		if got := e.reload(t, c).GetString("deprecatedReason"); got != "" {
			t.Fatalf("stored reason %q", got)
		}
	})

	t.Run("#url should return correct url for the collection", func(t *testing.T) {
		if got := urls.CollectionPath("", "abcdefghij"); got != "/collection/untitled-abcdefghij" {
			t.Fatalf("path = %q", got)
		}
	})

	t.Run("#url should return correct url with slugified collection name", func(t *testing.T) {
		if got := urls.CollectionPath("Test Collection", "abcdefghij"); got != "/collection/test-collection-abcdefghij" {
			t.Fatalf("path = %q", got)
		}
	})

	t.Run("#url should return untitled when collection name is empty", func(t *testing.T) {
		if got := urls.CollectionPath("", "abcdefghij"); got != "/collection/untitled-abcdefghij" {
			t.Fatalf("path = %q", got)
		}
	})

	t.Run("#membershipUserIds should return collection and group memberships", func(t *testing.T) {
		team := e.team(t, nil)
		var users []*core.Record
		for range 6 {
			users = append(users, e.user(t, team, "member"))
		}
		c := e.collection(t, team, users[0], map[string]any{"permission": ""})
		e.addGroup(t, c, e.group(t, team, "", users[0], users[1]), "read_write")
		e.addGroup(t, c, e.group(t, team, "", users[2], users[3]), "read_write")
		e.addUser(t, c, users[4], "read_write")
		e.addUser(t, c, users[5], "read_write")
		ids, err := policy.MemberUserIDs(e.app, "outlineCollectionId", c.Id, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) != 6 {
			t.Fatalf("expected 6 users, got %v", ids)
		}
	})
}

func TestNodeCollectionFindByPk(t *testing.T) {
	e := newEnv(t)
	find := func(t *testing.T, id string) *core.Record {
		t.Helper()
		c, err := collections.Find(e.app, id, false)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	t.Run("should return collection with collection Id", func(t *testing.T) {
		c := e.collection(t, nil, nil, nil)
		if got := find(t, c.Id); got == nil || got.Id != c.Id {
			t.Fatalf("found %v", got)
		}
	})

	t.Run("should throw when rejectOnEmpty is set and the id is malformed", func(t *testing.T) {
		if got := find(t, "not a valid id"); got != nil {
			t.Fatalf("found %v", got)
		}
	})

	t.Run("should return collection when urlId is present", func(t *testing.T) {
		c := e.collection(t, nil, nil, nil)
		if got := find(t, urls.Slugify(c.GetString("name"))+"-"+c.GetString("urlId")); got == nil || got.Id != c.Id {
			t.Fatalf("found %v", got)
		}
	})

	t.Run("should return collection when urlId is present, but missing slug", func(t *testing.T) {
		c := e.collection(t, nil, nil, nil)
		if got := find(t, c.GetString("urlId")); got == nil || got.Id != c.Id {
			t.Fatalf("found %v", got)
		}
	})

	t.Run("should return null when incorrect uuid type", func(t *testing.T) {
		c := e.collection(t, nil, nil, nil)
		if got := find(t, c.Id+"-incorrect"); got != nil {
			t.Fatalf("found %v", got.Id)
		}
	})

	t.Run("should return null when incorrect urlId length", func(t *testing.T) {
		c := e.collection(t, nil, nil, nil)
		if got := find(t, urls.Slugify(c.GetString("name"))+"-"+c.GetString("urlId")+"incorrect"); got != nil {
			t.Fatalf("found %v", got.Id)
		}
	})

	t.Run("should return null when no collection is found with uuid", func(t *testing.T) {
		if got := find(t, "a9e71a81-7342-4ea3-9889-9b9cc8f667da"); got != nil {
			t.Fatalf("found %v", got.Id)
		}
	})

	t.Run("should return null when no collection is found with urlId", func(t *testing.T) {
		if got := find(t, "test-collection-"+strings.Repeat("a", 15)); got != nil {
			t.Fatalf("found %v", got.Id)
		}
	})
}

// TestNodeCollectionSetIndex ports describe("#setIndex"), which runs on
// every Collection.create: collections.create here.
func TestNodeCollectionSetIndex(t *testing.T) {
	e := newEnv(t)

	t.Run("should set index before creating a collection", func(t *testing.T) {
		data := e.as(t, e.user(t, nil, "member")).Post("/api/collections.create", map[string]any{"name": "Indexed"}).Expect(t, http.StatusOK).Data()
		if !truthy(data["index"]) {
			t.Fatalf("index = %v", data["index"])
		}
	})

	t.Run("should resolve index collision when creating a collection", func(t *testing.T) {
		client := e.as(t, e.user(t, nil, "member"))
		first := client.Post("/api/collections.create", map[string]any{"name": "First"}).Expect(t, http.StatusOK).Data()
		second := client.Post("/api/collections.create", map[string]any{"name": "Second", "index": first["index"]}).Expect(t, http.StatusOK).Data()
		if !truthy(second["index"]) || second["index"] == first["index"] {
			t.Fatalf("indexes %v and %v", first["index"], second["index"])
		}
	})
}

// TestNodeCollectionArchive ports describe("#archiveWithCtx") through
// collections.archive.
func TestNodeCollectionArchive(t *testing.T) {
	e := newEnv(t)

	t.Run("should archive the collection and its non-archived documents", func(t *testing.T) {
		team := e.team(t, nil)
		user := e.user(t, team, "member")
		c := e.collection(t, team, nil, nil)
		author := e.user(t, team, "member")
		doc := testutil.Document(t, e.app, c, author, "Doc", nil)
		before, err := types.ParseDateTime("2024-01-01 00:00:00.000Z")
		if err != nil {
			t.Fatal(err)
		}
		alreadyArchived := testutil.Document(t, e.app, c, author, "Old", map[string]any{"archivedAt": before})

		// Only managers archive collections.
		e.addUser(t, c, user, "admin")
		e.as(t, user).Post("/api/collections.archive", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)

		c, doc, alreadyArchived = e.reload(t, c), e.reload(t, doc), e.reload(t, alreadyArchived)
		if c.GetDateTime("archivedAt").IsZero() || c.GetString("archivedById") != user.Id {
			t.Fatalf("collection archivedAt %v by %q", c.Get("archivedAt"), c.GetString("archivedById"))
		}
		if !doc.GetDateTime("archivedAt").Equal(c.GetDateTime("archivedAt")) || doc.GetString("lastModifiedById") != user.Id {
			t.Fatalf("document archivedAt %v by %q", doc.Get("archivedAt"), doc.GetString("lastModifiedById"))
		}
		if !alreadyArchived.GetDateTime("archivedAt").Equal(before) {
			t.Fatalf("expected the archived document to keep archivedAt, got %v", alreadyArchived.Get("archivedAt"))
		}
	})

	t.Run("should leave documents in other collections untouched", func(t *testing.T) {
		team := e.team(t, nil)
		user := e.user(t, team, "member")
		c := e.collection(t, team, user, nil)
		other := e.collection(t, team, nil, nil)
		doc := testutil.Document(t, e.app, other, user, "Other", nil)
		e.as(t, user).Post("/api/collections.archive", map[string]any{"id": c.Id}).Expect(t, http.StatusOK)
		if !e.reload(t, doc).GetDateTime("archivedAt").IsZero() {
			t.Fatal("expected the other collection's document not to be archived")
		}
	})
}

// TestNodeCollectionOwnersModel ports describe("#owners") through
// collections.add_user and collections.update, which run addOwner and
// removeOwner.
func TestNodeCollectionOwnersModel(t *testing.T) {
	e := newEnv(t)
	ownerEvents := func(t *testing.T, c *core.Record) [][2]string {
		t.Helper()
		var evs []*core.Record
		err := e.app.RecordQuery("events").
			AndWhere(dbx.HashExp{"outlineCollectionId": c.Id, "name": []any{"collections.add_owner", "collections.remove_owner"}}).
			OrderBy("createdAt ASC", "rowid ASC").All(&evs)
		if err != nil {
			t.Fatal(err)
		}
		out := make([][2]string, len(evs))
		for i, ev := range evs {
			out[i] = [2]string{ev.GetString("name"), ev.GetString("userId")}
		}
		return out
	}
	addOwner := func(t *testing.T, actor, c, owner *core.Record) {
		t.Helper()
		e.as(t, actor).Post("/api/collections.add_user", map[string]any{"id": c.Id, "userId": owner.Id, "owner": true}).Expect(t, http.StatusOK)
	}

	t.Run("should add an owner with the manage permission", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		owner := e.user(t, e.teamOf(t, admin), "member")
		c := e.collection(t, e.teamOf(t, admin), nil, nil)
		addOwner(t, admin, c, owner)
		if got := e.reload(t, c).GetStringSlice("ownerIds"); !slices.Equal(got, []string{owner.Id}) {
			t.Fatalf("ownerIds = %v", got)
		}
		if m := e.membership(c, owner); m == nil || m.GetString("permission") != "admin" {
			t.Fatalf("membership %v", m)
		}
		if got := ownerEvents(t, c); !slices.Equal(got, [][2]string{{"collections.add_owner", owner.Id}}) {
			t.Fatalf("events %v", got)
		}
	})

	t.Run("should remove an owner and keep their access", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		owner := e.user(t, e.teamOf(t, admin), "member")
		c := e.collection(t, e.teamOf(t, admin), nil, nil)
		addOwner(t, admin, c, owner)
		e.as(t, admin).Post("/api/collections.update", map[string]any{"id": c.Id, "ownerIds": []string{}}).Expect(t, http.StatusOK)
		if got := e.reload(t, c).GetStringSlice("ownerIds"); len(got) != 0 {
			t.Fatalf("ownerIds = %v", got)
		}
		if n := e.count(t, "user_permissions", dbx.HashExp{"outlineCollectionId": c.Id, "userId": owner.Id}); n != 1 {
			t.Fatalf("expected the owner to keep their membership, got %d", n)
		}
		want := [][2]string{{"collections.add_owner", owner.Id}, {"collections.remove_owner", owner.Id}}
		if got := ownerEvents(t, c); !slices.Equal(got, want) {
			t.Fatalf("events %v", got)
		}
	})

	t.Run("should keep owners added by another instance of the collection", func(t *testing.T) {
		admin := e.user(t, nil, "admin")
		team := e.teamOf(t, admin)
		first, second := e.user(t, team, "member"), e.user(t, team, "member")
		c := e.collection(t, team, nil, nil)
		addOwner(t, admin, c, first)
		addOwner(t, admin, c, second)
		if got := e.reload(t, c).GetStringSlice("ownerIds"); !slices.Equal(got, []string{first.Id, second.Id}) {
			t.Fatalf("ownerIds = %v", got)
		}
		want := [][2]string{{"collections.add_owner", first.Id}, {"collections.add_owner", second.Id}}
		if got := ownerEvents(t, c); !slices.Equal(got, want) {
			t.Fatalf("events %v", got)
		}
	})
}
