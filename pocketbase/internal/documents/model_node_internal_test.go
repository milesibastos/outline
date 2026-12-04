package documents

// These tests port server/models/Document.test.ts, one subtest group per
// describe block, on one app. Its commentCount cases need the comments
// hooks, so they are in model_node_test.go, and the
// findAllParentDocumentIds ones are in internal/shares, which ports it.
//
// Some cases test Sequelize options the Go port has no use for, and are
// left out:
//   - findByPk's includeContent, where and rejectOnEmpty-as-error options,
//     and its state fallback: Find always loads the whole record and
//     returns nil for a missing one.
//   - findAllWithCtx's loading of text: records always hold every column.
//   - findAllChildDocumentIds with paranoid: false. Their only callers, CollaborationAuthorizationProcessor and
//     RevokeUserNotificationsTask, are ported with their own queries in
//     internal/collab and internal/notifications.
//   - membershipWhere's cache invalidation: Go has no cache, so those cases
//     check that the query follows membership changes.

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// modelFixture is exportFixture with the hooks registered as in main.go, so
// documents behave as the Node model does on save.
type modelFixture struct {
	*exportFixture
	users int
}

func TestNodeDocumentModel(t *testing.T) {
	f := newModelFixture(t)
	for _, group := range []struct {
		name string
		run  func(*testing.T, *modelFixture)
	}{
		{"#restoreTo", nodeRestoreTo},
		{"#getSummary", nodeGetSummary},
		{"#destroyWithCtx", nodeDestroyWithCtx},
		{"#save", nodeSave},
		{"#findAllChildDocumentIds", nodeFindAllChildDocumentIds},
		{"#toNavigationNode", nodeToNavigationNode},
		{"#membershipUserIds", nodeMembershipUserIds},
		{"#membershipWhere", nodeMembershipWhere},
		{"#findByPk", nodeFindByPk},
		{"#findAllWithCtx access", nodeFindAllWithCtxAccess},
		{"tasks", nodeTasks},
		{"#owners", nodeOwners},
	} {
		t.Run(group.name, func(t *testing.T) { group.run(t, f) })
	}
}

func newModelFixture(t *testing.T) *modelFixture {
	t.Helper()
	f := newExportFixture(t)
	repo.RegisterHooks(f.app, f.deps.Events)
	events.Register(f.app, f.deps.Events, slices.Concat(collections.Audited, Audited)...)
	collections.Register(f.app, f.deps)
	Register(f.app, f.deps)
	return &modelFixture{exportFixture: f}
}

// member is buildUser: a new user of the team.
func (f *modelFixture) member(t *testing.T, role string) *core.Record {
	t.Helper()
	f.users++
	return testutil.User(t, f.app, f.team, fmt.Sprintf("user%d@acme.test", f.users), role)
}

func (f *modelFixture) request(user *core.Record) *service.Request {
	return service.NewTaskRequest(context.Background(), f.app, f.deps, user, f.team, testIP)
}

// document is buildDocument: a published document of c by the fixture's
// user, with values. Without c it is a draft outside any collection.
func (f *modelFixture) document(t *testing.T, c *core.Record, values map[string]any) *core.Record {
	t.Helper()
	f.urlIDs++
	data := map[string]any{
		"title": "This is a test document", "text": "This is the text in an example document",
		"urlId": fmt.Sprintf("doc%07d", f.urlIDs), "teamId": f.team.Id,
		"createdById": f.user.Id, "lastModifiedById": f.user.Id, "publishedAt": types.NowDateTime(),
	}
	if c != nil {
		data["outlineCollectionId"] = c.Id
	}
	maps.Copy(data, values)
	return testutil.Save(t, f.app, "documents", data)
}

// child is a published document of c under parent.
func (f *modelFixture) child(t *testing.T, c, parent *core.Record, title string) *core.Record {
	t.Helper()
	return f.document(t, c, map[string]any{"parentDocumentId": parent.Id, "title": title})
}

// foreignDocument is a document of another team.
func (f *modelFixture) foreignDocument(t *testing.T) *core.Record {
	t.Helper()
	team := testutil.Team(t, f.app, "Other")
	f.users++
	user := testutil.User(t, f.app, team, fmt.Sprintf("foreign%d@other.test", f.users), "admin")
	c := testutil.Collection(t, f.app, user, "Other", "read_write")
	return testutil.Document(t, f.app, c, user, "Foreign", nil)
}

// group is buildGroup with members.
func (f *modelFixture) group(t *testing.T, members ...*core.Record) *core.Record {
	t.Helper()
	g := testutil.Save(t, f.app, "groups", map[string]any{"name": "Group", "teamId": f.team.Id, "createdById": f.user.Id})
	for _, u := range members {
		f.joinGroup(t, g, u)
	}
	return g
}

func (f *modelFixture) joinGroup(t *testing.T, g, user *core.Record) *core.Record {
	t.Helper()
	return testutil.Save(t, f.app, "group_users", map[string]any{"groupId": g.Id, "userId": user.Id, "createdById": f.user.Id})
}

// grant is UserMembership.create, or GroupMembership.create when member is
// a group, on target, a document or a collection.
func (f *modelFixture) grant(t *testing.T, target, member *core.Record, permission string) *core.Record {
	t.Helper()
	table, key := "user_permissions", "userId"
	if member.Collection().Name == "groups" {
		table, key = "group_permissions", "groupId"
	}
	scope := "documentId"
	if target.Collection().Name == "collections" {
		scope = "outlineCollectionId"
	}
	return testutil.Save(t, f.app, table, map[string]any{key: member.Id, scope: target.Id, "createdById": f.user.Id, "permission": permission})
}

func (f *modelFixture) delete(t *testing.T, rec *core.Record) {
	t.Helper()
	if err := f.app.Delete(rec); err != nil {
		t.Fatal(err)
	}
}

// rename saves the document with a new title, as document.title = title;
// document.save() does.
func (f *modelFixture) rename(t *testing.T, d *core.Record, title string) *core.Record {
	t.Helper()
	d = f.reload(t, d)
	f.set(t, d, "title", title)
	return d
}

func expectIDs(t *testing.T, got []string, want ...*core.Record) {
	t.Helper()
	var ids []string
	for _, r := range want {
		ids = append(ids, r.Id)
	}
	if !slices.Equal(got, ids) {
		t.Fatalf("got ids %v, want %v", got, ids)
	}
}

// expectSameIDs is expectIDs in any order.
func expectSameIDs(t *testing.T, got []string, want ...*core.Record) {
	t.Helper()
	got = slices.Sorted(slices.Values(got))
	slices.SortFunc(want, func(a, b *core.Record) int { return strings.Compare(a.Id, b.Id) })
	expectIDs(t, got, want...)
}

func nodeRestoreTo(t *testing.T, f *modelFixture) {

	for _, status := range []string{"archived", "deleted"} {
		t.Run(fmt.Sprintf("should clear a reason saved after an %s document was loaded", status), func(t *testing.T) {
			c := f.collection(t, "Collection")

			// PocketBase writes every column on save, so d is loaded with a
			// reason of its own: restoreTo must clear it, or the save writes it.
			d := f.document(t, c, map[string]any{status + "At": types.NowDateTime(), "deprecatedReason": "Earlier"})

			// Another request saves a reason after the restore loaded d.
			if _, err := f.app.DB().Update(documentsName, dbx.Params{"deprecatedReason": "Outdated"}, dbx.HashExp{"id": d.Id}).Execute(); err != nil {
				t.Fatal(err)
			}
			if err := restoreTo(f.request(f.user), f.app, d, c); err != nil {
				t.Fatal(err)
			}
			got := f.reload(t, d)
			if got.GetString("archivedAt") != "" || got.GetString("deletedAt") != "" {
				t.Fatalf("expected an active document, got %v", got.PublicExport())
			}
			if reason := got.GetString("deprecatedReason"); reason != "" {
				t.Fatalf("deprecatedReason = %q", reason)
			}
		})

		t.Run(fmt.Sprintf("should move an %s document to the root when restored into another collection", status), func(t *testing.T) {
			source, destination := f.collection(t, "Source"), f.collection(t, "Destination")
			parent := f.document(t, source, nil)
			d := f.document(t, source, map[string]any{"parentDocumentId": parent.Id, status + "At": types.NowDateTime()})

			if err := restoreTo(f.request(f.user), f.app, d, destination); err != nil {
				t.Fatal(err)
			}
			got := f.reload(t, d)
			if got.GetString("outlineCollectionId") != destination.Id || got.GetString("parentDocumentId") != "" {
				t.Fatalf("expected the root of the destination, got %v", got.PublicExport())
			}
			if !slices.ContainsFunc(Structure(f.reload(t, destination)), func(n Node) bool { return n.ID == d.Id }) {
				t.Fatal("expected the document at the root of the destination's structure")
			}
		})
	}

	t.Run("should keep the parent when restored into the same collection", func(t *testing.T) {
		c := f.collection(t, "Collection")
		parent := f.document(t, c, nil)
		d := f.document(t, c, map[string]any{"parentDocumentId": parent.Id, "archivedAt": types.NowDateTime()})

		if err := restoreTo(f.request(f.user), f.app, d, c); err != nil {
			t.Fatal(err)
		}
		if got := f.reload(t, d).GetString("parentDocumentId"); got != parent.Id {
			t.Fatalf("parentDocumentId = %q, want %q", got, parent.Id)
		}
	})
}

// nodeGetSummary checks the line summaryOf picks. Stripping
// markdown is the sidecar's plain text conversion, which the stub skips.
func nodeGetSummary(t *testing.T, f *modelFixture) {
	summary := func(t *testing.T, version int, text string) string {
		t.Helper()
		d := f.document(t, nil, map[string]any{"text": text})
		d.Set("version", version)
		got, err := summaryOf(context.Background(), f.deps.Content, d, records.JSON(d, "content"))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	t.Run("should strip markdown", func(t *testing.T) {
		if got := summary(t, 1, "paragraph\n\nparagraph 2"); got != "paragraph" {
			t.Fatalf("summary = %q", got)
		}
	})

	t.Run("should strip title when no version", func(t *testing.T) {
		if got := summary(t, 0, "Heading\n\nparagraph"); got != "paragraph" {
			t.Fatalf("summary = %q", got)
		}
	})
}

func nodeDestroyWithCtx(t *testing.T, f *modelFixture) {
	destroyAs := func(t *testing.T, d, user *core.Record) {
		t.Helper()
		// Loaded as the endpoints load it, so the hooks see its saved state.
		if err := Destroy(f.request(user), f.app, f.reload(t, d)); err != nil {
			t.Fatal(err)
		}
		got := f.reload(t, d)
		if got.GetString("lastModifiedById") != user.Id || got.GetString("deletedAt") == "" {
			t.Fatalf("expected a document deleted by %s, got %v", user.Id, got.PublicExport())
		}
	}

	t.Run("should soft delete and set last modified", func(t *testing.T) {
		destroyAs(t, f.document(t, f.collection(t, "Collection"), nil), f.member(t, "member"))
	})

	t.Run("should soft delete archived", func(t *testing.T) {
		d := f.document(t, f.collection(t, "Collection"), map[string]any{"archivedAt": types.NowDateTime()})
		destroyAs(t, d, f.member(t, "member"))
	})

	t.Run("should soft delete archived document in an archived collection", func(t *testing.T) {
		c := f.collection(t, "Archived")
		f.set(t, c, "archivedAt", types.NowDateTime())
		d := f.document(t, c, map[string]any{"archivedAt": types.NowDateTime()})
		f.structure(t, c, node(d))

		destroyAs(t, d, f.user)
		if nodes := Structure(f.reload(t, c)); len(nodes) != 0 {
			t.Fatalf("documentStructure = %v, want []", nodes)
		}
	})

	t.Run("should delete draft without collection", func(t *testing.T) {
		destroyAs(t, f.document(t, nil, map[string]any{"publishedAt": ""}), f.member(t, "member"))
	})
}

// searchMatches reports whether the document's row in the FTS5 index
// matches the query.
func (f *modelFixture) searchMatches(t *testing.T, d *core.Record, query string) bool {
	t.Helper()
	var n int
	err := f.app.DB().NewQuery(`
		SELECT count(*) FROM _documents_fts
		JOIN _documents_search_ids m ON m.rid = _documents_fts.rowid
		WHERE m.id = {:id} AND _documents_fts MATCH {:query}`).
		Bind(dbx.Params{"id": d.Id, "query": query}).Row(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func nodeSave(t *testing.T, f *modelFixture) {

	t.Run("should have empty previousTitles by default", func(t *testing.T) {
		d := f.document(t, nil, nil)
		if titles := f.reload(t, d).GetStringSlice("previousTitles"); len(titles) != 0 {
			t.Fatalf("previousTitles = %v", titles)
		}
	})

	t.Run("should include previousTitles on save", func(t *testing.T) {
		d := f.rename(t, f.document(t, nil, nil), "test")
		if titles := d.GetStringSlice("previousTitles"); len(titles) != 1 {
			t.Fatalf("previousTitles = %v", titles)
		}
	})

	t.Run("should not duplicate previousTitles", func(t *testing.T) {
		d := f.document(t, nil, nil)
		for _, title := range []string{"test", "example", "test"} {
			d = f.rename(t, d, title)
		}
		if titles := d.GetStringSlice("previousTitles"); len(titles) != 3 {
			t.Fatalf("previousTitles = %v", titles)
		}
	})

	// Postgres limits a tsvector to 1MB, and Outline halves the text until
	// it fits. FTS5 has no such limit; the text is capped at 1,000,000
	// characters, and the title and previous titles are indexed with it.
	indexes := func(t *testing.T, tokens []string) {
		t.Helper()
		d := f.document(t, nil, map[string]any{"title": "Original"})
		d = f.reload(t, d)
		d.Set("title", "Unique tokens")
		d.Set("text", strings.Join(tokens, " "))
		if err := f.app.Save(d); err != nil {
			t.Fatal(err)
		}
		for _, query := range []string{"title:unique", "previousTitles:original", `text:"` + tokens[0] + `"`} {
			if !f.searchMatches(t, d, query) {
				t.Fatalf("expected the document to match %s", query)
			}
		}
	}

	t.Run("should index text whose search vector exceeds the tsvector limit", func(t *testing.T) {
		tokens := make([]string, 40_000)
		for i := range tokens {
			sum := md5.Sum([]byte(strconv.Itoa(i)))
			tokens[i] = hex.EncodeToString(sum[:])
		}
		indexes(t, tokens)
	})

	t.Run("should index text whose shorter prefix still exceeds the tsvector limit", func(t *testing.T) {
		tokens := make([]string, 120_000)
		for i := range tokens {
			tokens[i] = string([]rune{rune(19_968 + i%20_000), rune(19_968 + i/20_000)})
		}
		indexes(t, tokens)
	})
}

func nodeFindAllChildDocumentIds(t *testing.T, f *modelFixture) {
	children := func(t *testing.T, d *core.Record, where string) []string {
		t.Helper()
		ids, err := childDocumentIDs(f.app, d.Id, where)
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}

	t.Run("should return empty array if no children", func(t *testing.T) {
		d := f.document(t, f.collection(t, "Collection"), map[string]any{"title": "test"})
		expectIDs(t, children(t, d, ""))
	})

	t.Run("should return nested child document ids", func(t *testing.T) {
		c := f.collection(t, "Collection")
		d := f.document(t, c, map[string]any{"title": "test"})
		d2 := f.child(t, c, d, "test")
		d3 := f.child(t, c, d2, "test")
		expectIDs(t, children(t, d, ""), d2, d3)
	})

	t.Run("should apply where filter and prune unmatched branches", func(t *testing.T) {
		c := f.collection(t, "Collection")
		d := f.document(t, c, map[string]any{"title": "test"})
		published := f.child(t, c, d, "published")
		draft := f.draft(t, c, "draft", d.Id)
		f.child(t, c, draft, "published under draft")

		// The draft branch is pruned, so its descendants are not traversed.
		expectIDs(t, children(t, d, "documents.publishedAt != ''"), published)
	})

	t.Run("should include soft-deleted children when paranoid is false", func(t *testing.T) {
		c := f.collection(t, "Collection")
		d := f.document(t, c, map[string]any{"title": "test"})
		child := f.child(t, c, d, "child")
		f.set(t, child, "deletedAt", types.NowDateTime())

		// Only the default (paranoid) half applies, see the file comment.
		expectIDs(t, children(t, d, ""))
	})
}

func nodeToNavigationNode(t *testing.T, f *modelFixture) {

	t.Run("should build the nested tree of published children", func(t *testing.T) {
		c := f.collection(t, "Collection")
		root := f.document(t, c, map[string]any{"title": "Root"})
		childA := f.child(t, c, root, "Child A")
		childB := f.child(t, c, root, "Child B")
		grandchild := f.child(t, c, childA, "Grandchild")
		f.document(t, c, map[string]any{"parentDocumentId": root.Id, "publishedAt": ""})

		n, err := navigationNode(f.app, root, false)
		if err != nil {
			t.Fatal(err)
		}
		if n.ID != root.Id || n.URL != urls.DocumentPath("Root", root.GetString("urlId")) {
			t.Fatalf("node = %+v", n)
		}
		var ids []string
		for _, c := range n.Children {
			ids = append(ids, c.ID)
		}
		expectSameIDs(t, ids, childA, childB)
		nodeA := n.Children[slices.IndexFunc(n.Children, func(c Node) bool { return c.ID == childA.Id })]
		if nodeA.Title != "Child A" || nodeA.URL != urls.DocumentPath("Child A", childA.GetString("urlId")) {
			t.Fatalf("child A = %+v", nodeA)
		}
		wantChildren := []Node{{
			ID: grandchild.Id, Title: "Grandchild",
			URL: urls.DocumentPath("Grandchild", grandchild.GetString("urlId")), Children: []Node{},
		}}
		if !reflect.DeepEqual(nodeA.Children, wantChildren) {
			t.Fatalf("child A's children = %+v, want %+v", nodeA.Children, wantChildren)
		}
	})

	t.Run("should only include archived children when requested", func(t *testing.T) {
		c := f.collection(t, "Collection")
		root := f.document(t, c, nil)
		archived := f.document(t, c, map[string]any{"parentDocumentId": root.Id, "archivedAt": types.NowDateTime()})

		for includeArchived, want := range map[bool][]*core.Record{false: nil, true: {archived}} {
			n, err := navigationNode(f.app, root, includeArchived)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, c := range n.Children {
				ids = append(ids, c.ID)
			}
			expectIDs(t, ids, want...)
		}
	})
}

func nodeMembershipUserIds(t *testing.T, f *modelFixture) {

	t.Run("should return unique users with direct and group memberships", func(t *testing.T) {
		direct, grouped, both := f.member(t, "member"), f.member(t, "member"), f.member(t, "member")
		d := f.document(t, f.collection(t, "Collection"), nil)
		f.grant(t, d, f.group(t, grouped, both), policy.PermissionRead)
		f.grant(t, d, direct, policy.PermissionReadWrite)
		f.grant(t, d, both, policy.PermissionRead)

		ids, err := policy.MemberUserIDs(f.app, "documentId", d.Id, "")
		if err != nil {
			t.Fatal(err)
		}
		expectSameIDs(t, ids, direct, grouped, both)

		writers, err := policy.MemberUserIDs(f.app, "documentId", d.Id, policy.PermissionReadWrite)
		if err != nil {
			t.Fatal(err)
		}
		expectIDs(t, writers, direct)
	})
}

func nodeMembershipWhere(t *testing.T, f *modelFixture) {
	membershipIDs := func(t *testing.T, user *core.Record) []string {
		t.Helper()
		var ids []string
		if err := f.app.DB().Select("id").From(documentsName).Where(policy.MembershipDocuments(user.Id)).Column(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}

	// shared is a document of another user of the team.
	shared := func(t *testing.T) (*core.Record, *core.Record) {
		t.Helper()
		return f.member(t, "member"), f.document(t, f.collection(t, "Collection"), nil)
	}

	t.Run("should return empty array when the user has no document memberships", func(t *testing.T) {
		expectIDs(t, membershipIDs(t, f.member(t, "member")))
	})

	t.Run("should return documents shared directly with the user", func(t *testing.T) {
		user, d := shared(t)
		f.grant(t, d, user, policy.PermissionRead)
		expectIDs(t, membershipIDs(t, user), d)
	})

	t.Run("should return documents shared with the user through a group", func(t *testing.T) {
		user, d := shared(t)
		f.grant(t, d, f.group(t, user), policy.PermissionRead)
		expectIDs(t, membershipIDs(t, user), d)
	})

	t.Run("should deduplicate documents shared both directly and through a group", func(t *testing.T) {
		user, d := shared(t)
		f.grant(t, d, user, policy.PermissionRead)
		f.grant(t, d, f.group(t, user), policy.PermissionRead)
		expectIDs(t, membershipIDs(t, user), d)
	})

	t.Run("should not return memberships of other users or collections", func(t *testing.T) {
		user := f.member(t, "member")
		c := f.collection(t, "Collection")
		d := f.document(t, c, nil)
		f.grant(t, d, f.user, policy.PermissionRead)
		f.grant(t, c, user, policy.PermissionRead)
		expectIDs(t, membershipIDs(t, user))
	})

	t.Run("should not return documents from deleted group memberships", func(t *testing.T) {
		user, d := shared(t)
		m := f.grant(t, d, f.group(t, user), policy.PermissionRead)
		f.set(t, m, "deletedAt", types.NowDateTime())
		expectIDs(t, membershipIDs(t, user))
	})

	t.Run("should update when a direct membership is added or removed", func(t *testing.T) {
		user, d := shared(t)
		expectIDs(t, membershipIDs(t, user))
		m := f.grant(t, d, user, policy.PermissionRead)
		expectIDs(t, membershipIDs(t, user), d)
		f.delete(t, m)
		expectIDs(t, membershipIDs(t, user))
	})

	t.Run("should update when a group membership is added or removed", func(t *testing.T) {
		user, d := shared(t)
		g := f.group(t, user)
		expectIDs(t, membershipIDs(t, user))
		m := f.grant(t, d, g, policy.PermissionRead)
		expectIDs(t, membershipIDs(t, user), d)
		f.set(t, m, "deletedAt", types.NowDateTime())
		expectIDs(t, membershipIDs(t, user))
	})

	t.Run("should update when the user joins or leaves a group", func(t *testing.T) {
		user, d := shared(t)
		g := f.group(t)
		f.grant(t, d, g, policy.PermissionRead)
		expectIDs(t, membershipIDs(t, user))
		groupUser := f.joinGroup(t, g, user)
		expectIDs(t, membershipIDs(t, user), d)
		f.delete(t, groupUser)
		expectIDs(t, membershipIDs(t, user))
	})
}

func nodeFindByPk(t *testing.T, f *modelFixture) {
	find := func(t *testing.T, id string) *core.Record {
		t.Helper()
		d, err := Find(f.app, id, false)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}

	t.Run("should return document when urlId is correct", func(t *testing.T) {
		d := f.document(t, nil, nil)
		id := strings.TrimPrefix(urls.DocumentPath(d.GetString("title"), d.GetString("urlId")), "/doc/")
		if got := find(t, id); got == nil || got.Id != d.Id {
			t.Fatalf("expected %s for %q", d.Id, id)
		}
	})

	t.Run("should return document when urlId is given without the slug prefix", func(t *testing.T) {
		d := f.document(t, nil, nil)
		if got := find(t, d.GetString("urlId")); got == nil || got.Id != d.Id {
			t.Fatalf("expected %s", d.Id)
		}
	})

	t.Run("should test with rejectOnEmpty flag", func(t *testing.T) {
		d := f.document(t, nil, nil)
		for _, id := range []string{d.Id, d.GetString("urlId")} {
			if find(t, id) == nil {
				t.Fatalf("expected a document for %q", id)
			}
		}
		for _, id := range []string{"0e8280ea-7b4c-40e5-98ba-ec8a2f00f5e8", "not a valid id", "123"} {
			if got := find(t, id); got != nil {
				t.Fatalf("expected no document for %q, got %s", id, got.Id)
			}
		}
	})
}

func nodeFindAllWithCtxAccess(t *testing.T, f *modelFixture) {
	// expectAccessible checks how many of the documents the user can read.
	expectAccessible := func(t *testing.T, user *core.Record, want int, ids ...*core.Record) {
		t.Helper()
		actor, err := policy.ActorFor(f.app, user)
		if err != nil {
			t.Fatal(err)
		}
		in := make([]any, len(ids))
		for i, d := range ids {
			in[i] = d.Id
		}
		var found []string
		err = f.app.DB().Select("id").From(documentsName).
			Where(policy.AccessibleDocuments(actor, false)).
			AndWhere(dbx.In("id", in...)).Column(&found)
		if err != nil {
			t.Fatal(err)
		}
		if len(found) != want {
			t.Fatalf("got %d documents, want %d", len(found), want)
		}
	}

	t.Run("should return documents filtered to user access", func(t *testing.T) {
		user := f.member(t, "member")
		d1 := f.document(t, f.collection(t, "One"), nil)
		d2 := f.document(t, f.collection(t, "Two"), nil)
		expectAccessible(t, user, 2, d1, d2, f.foreignDocument(t))
	})

	t.Run("should return documents filtered to private collection access", func(t *testing.T) {
		user := f.member(t, "member")
		private := f.collection(t, "Private")
		f.set(t, private, "permission", "")
		d1 := f.document(t, private, nil)
		d2 := f.document(t, f.collection(t, "Open"), nil)
		expectAccessible(t, user, 1, d1, d2, f.foreignDocument(t))
	})

	t.Run("should return documents filtered to guest access", func(t *testing.T) {
		guest := f.member(t, "guest")
		d1 := f.document(t, f.collection(t, "Open"), nil)
		c := f.collection(t, "Shared")
		f.grant(t, c, guest, policy.PermissionRead)
		d2 := f.document(t, c, nil)
		expectAccessible(t, guest, 1, d1, d2, f.foreignDocument(t))
	})

	unfiled := map[string]any{"publishedAt": "", "outlineCollectionId": ""}

	t.Run("should not return another user's unfiled draft", func(t *testing.T) {
		expectAccessible(t, f.member(t, "member"), 0, f.document(t, nil, unfiled))
	})

	t.Run("should return the user's own unfiled draft", func(t *testing.T) {
		user := f.member(t, "member")
		draft := f.document(t, nil, map[string]any{"publishedAt": "", "createdById": user.Id, "lastModifiedById": user.Id})
		expectAccessible(t, user, 1, draft)
	})

	t.Run("should return an unfiled draft shared with the user", func(t *testing.T) {
		user := f.member(t, "member")
		draft := f.document(t, nil, unfiled)
		f.grant(t, draft, user, policy.PermissionRead)
		expectAccessible(t, user, 1, draft)
	})
}

// checklist is a document with a checkbox list of items, checked or not.
func checklist(checked ...bool) map[string]any {
	items := []any{}
	for _, c := range checked {
		items = append(items, map[string]any{
			"type": "checkbox_item", "attrs": map[string]any{"checked": c},
			"content": []any{map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "list item"}}}},
		})
	}
	return map[string]any{"type": "doc", "content": []any{map[string]any{"type": "checkbox_list", "content": items}}}
}

// nodeTasks ports the "tasks" cases. Parsing markdown into
// checkbox lists is the sidecar's work, so the documents get content.
func nodeTasks(t *testing.T, f *modelFixture) {
	expectTasks := func(t *testing.T, d *core.Record, completed, total int) {
		t.Helper()
		got := present.Tasks(records.JSON(f.reload(t, d), "content"))
		if got.Completed != completed || got.Total != total {
			t.Fatalf("tasks = %+v, want %d of %d", got, completed, total)
		}
	}

	t.Run("should return tasks keys set to 0 if check items isn't present", func(t *testing.T) {
		expectTasks(t, f.document(t, nil, map[string]any{"text": "text"}), 0, 0)
	})

	t.Run("should return tasks keys set to 0 if the text contains broken check items", func(t *testing.T) {
		d := f.document(t, nil, map[string]any{"text": "- [x ] test\n\n- [ x ] test\n\n- [  ] test"})
		expectTasks(t, d, 0, 0)
	})

	t.Run("should return tasks", func(t *testing.T) {
		expectTasks(t, f.document(t, nil, map[string]any{"content": checklist(true, false)}), 1, 2)
	})

	t.Run("should update tasks on save", func(t *testing.T) {
		d := f.document(t, nil, map[string]any{"content": checklist(true, false)})
		expectTasks(t, d, 1, 2)
		f.set(t, f.reload(t, d), "content", checklist(true, false, false))
		expectTasks(t, d, 1, 3)
	})
}

func nodeOwners(t *testing.T, f *modelFixture) {
	// ownerEvents are the document's owner events, in order.
	ownerEvents := func(d *core.Record) [][2]string {
		out := [][2]string{}
		for _, e := range f.deps.Events.(*testutil.Events).All() {
			if e.DocumentID == d.Id && (e.Name == "documents.add_owner" || e.Name == "documents.remove_owner") {
				out = append(out, [2]string{e.Name, e.UserID})
			}
		}
		return out
	}

	// addOwner is Document.addOwner as documents.add_user with an owner
	// does it: the document is loaded in the write transaction, which
	// SQLite runs one at a time, so the owners it adds to are current.
	addOwner := func(t *testing.T, d, user *core.Record) {
		t.Helper()
		err := f.app.RunInTransaction(func(tx core.App) error {
			fresh, err := Find(tx, d.Id, false)
			if err != nil {
				return err
			}
			_, err = setOwners(f.request(f.user), tx, fresh, append(fresh.GetStringSlice("ownerIds"), user.Id))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	expectOwners := func(t *testing.T, d *core.Record, want ...*core.Record) {
		t.Helper()
		expectIDs(t, f.reload(t, d).GetStringSlice("ownerIds"), want...)
	}

	t.Run("should add an owner with the manage permission", func(t *testing.T) {
		owner := f.member(t, "member")
		d := f.document(t, f.collection(t, "Collection"), nil)
		addOwner(t, d, owner)

		expectOwners(t, d, owner)
		m, err := f.app.FindFirstRecordByFilter("user_permissions", "documentId = {:d} && userId = {:u}", dbx.Params{"d": d.Id, "u": owner.Id})
		if err != nil {
			t.Fatal(err)
		}
		if p := m.GetString("permission"); p != policy.PermissionAdmin {
			t.Fatalf("permission = %q", p)
		}
		if got, want := ownerEvents(d), [][2]string{{"documents.add_owner", owner.Id}}; !reflect.DeepEqual(got, want) {
			t.Fatalf("events = %v, want %v", got, want)
		}
	})

	t.Run("should remove an owner and keep their access", func(t *testing.T) {
		owner := f.member(t, "member")
		d := f.document(t, f.collection(t, "Collection"), nil)
		addOwner(t, d, owner)
		if _, err := removeOwner(f.request(f.user), f.app, f.reload(t, d), owner.Id); err != nil {
			t.Fatal(err)
		}

		expectOwners(t, d)
		if n := testutil.Count(t, f.app, "user_permissions", dbx.HashExp{"documentId": d.Id, "userId": owner.Id}); n != 1 {
			t.Fatalf("memberships = %d, want 1", n)
		}
		want := [][2]string{{"documents.add_owner", owner.Id}, {"documents.remove_owner", owner.Id}}
		if got := ownerEvents(d); !reflect.DeepEqual(got, want) {
			t.Fatalf("events = %v, want %v", got, want)
		}
	})

	t.Run("should keep owners added by another instance of the document", func(t *testing.T) {
		first, second := f.member(t, "member"), f.member(t, "member")
		d := f.document(t, f.collection(t, "Collection"), nil)
		stale := f.reload(t, d)
		addOwner(t, d, first)
		addOwner(t, stale, second)

		expectOwners(t, d, first, second)
		want := [][2]string{{"documents.add_owner", first.Id}, {"documents.add_owner", second.Id}}
		if got := ownerEvents(d); !reflect.DeepEqual(got, want) {
			t.Fatalf("events = %v, want %v", got, want)
		}
	})
}
