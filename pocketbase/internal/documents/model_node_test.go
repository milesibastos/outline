package documents_test

// These tests port the commentCount cases of server/models/Document.test.ts,
// which need the comments hooks. Go has no counter cache, so the cases on
// its invalidation check that the count follows the change. The other
// cases are in model_node_internal_test.go.

import (
	"net/http"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/comments"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func TestNodeDocumentCommentCount(t *testing.T) {
	f := setup(t)
	comments.Register(f.app, service.Deps{Content: f.stub, Collab: f.stub, Jobs: f.jobs}.WithDefaults(f.app))

	document := func(t *testing.T) *core.Record {
		t.Helper()
		data := f.as(t, f.admin).Post("/api/documents.create", map[string]any{
			"collectionId": f.open.Id, "title": "Commented", "publish": true,
		}).Expect(t, http.StatusOK).Data()
		return f.find(t, "documents", data["id"].(string))
	}
	// comment is buildComment, a reply when parent is set.
	comment := func(t *testing.T, d, parent *core.Record) *core.Record {
		t.Helper()
		fields := map[string]any{"documentId": d.Id, "createdById": f.member.Id, "data": `{"type":"doc"}`}
		if parent != nil {
			fields["parentCommentId"] = parent.Id
		}
		return testutil.Save(t, f.app, "comments", fields)
	}
	resolve := func(t *testing.T, c *core.Record) {
		t.Helper()
		c.Set("resolvedAt", types.NowDateTime())
		c.Set("resolvedById", f.member.Id)
		if err := f.app.Save(c); err != nil {
			t.Fatal(err)
		}
	}
	expectCount := func(t *testing.T, d *core.Record, want int64) {
		t.Helper()
		got, err := documents.CommentCount(f.app, d.Id)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("commentCount = %d, want %d", got, want)
		}
	}

	t.Run("returns 0 for a document with no comments", func(t *testing.T) {
		expectCount(t, document(t), 0)
	})

	t.Run("counts unresolved threads and their replies", func(t *testing.T) {
		d := document(t)
		comment(t, d, comment(t, d, nil))
		expectCount(t, d, 2)
	})

	t.Run("excludes resolved threads and their replies", func(t *testing.T) {
		d := document(t)
		resolved := comment(t, d, nil)
		resolve(t, resolved)
		comment(t, d, resolved)
		comment(t, d, nil)
		expectCount(t, d, 1)
	})

	t.Run("invalidates the cached count when a comment is destroyed", func(t *testing.T) {
		d := document(t)
		c := comment(t, d, nil)
		comment(t, d, nil)
		expectCount(t, d, 2)

		testutil.Set(t, f.app, c, "deletedAt", types.NowDateTime())
		expectCount(t, d, 1)
	})

	t.Run("invalidates the cached count when a thread is resolved", func(t *testing.T) {
		d := document(t)
		thread := comment(t, d, nil)
		comment(t, d, thread)
		expectCount(t, d, 2)

		resolve(t, thread)
		expectCount(t, d, 0)
	})

	t.Run("invalidates the cached count when a resolved thread is unresolved", func(t *testing.T) {
		d := document(t)
		thread := comment(t, d, nil)
		resolve(t, thread)
		expectCount(t, d, 0)

		thread.Set("resolvedAt", "")
		thread.Set("resolvedById", "")
		if err := f.app.Save(thread); err != nil {
			t.Fatal(err)
		}
		expectCount(t, d, 1)
	})
}
