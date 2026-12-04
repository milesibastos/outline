package shares_test

// These tests port the findAllParentDocumentIds cases of
// server/models/Document.test.ts. Its paranoid: false option has no caller
// in Go, so only the default half of the last case applies.

import (
	"context"
	"database/sql"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/shares"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func TestNodeDocumentFindAllParentDocumentIds(t *testing.T) {
	f := setup(t)
	expectParents := func(t *testing.T, d *core.Record, want ...*core.Record) {
		t.Helper()
		got, err := shares.ParentDocumentIDs(f.app, d)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, r := range want {
			ids = append(ids, r.Id)
		}
		if !slices.Equal(got, ids) {
			t.Fatalf("parents = %v, want %v", got, ids)
		}
	}

	// family is a document with a child and a grandchild.
	family := func(t *testing.T) (parent, child, grandchild *core.Record) {
		t.Helper()
		parent = f.doc(t, f.open, f.admin, nil)
		child = f.doc(t, f.open, f.admin, map[string]any{"parentDocumentId": parent.Id})
		grandchild = f.doc(t, f.open, f.admin, map[string]any{"parentDocumentId": child.Id})
		return parent, child, grandchild
	}

	t.Run("should return empty array if there is no parent", func(t *testing.T) {
		expectParents(t, f.doc(t, f.open, f.admin, nil))
	})

	// ParentDocumentIDs runs one recursive query, counted on the database
	// reads go to.
	t.Run("should return nested parent document ids in one query", func(t *testing.T) {
		parent, child, grandchild := family(t)
		db, ok := f.app.ConcurrentDB().(*dbx.DB)
		if !ok {
			t.Fatalf("unexpected builder %T", f.app.ConcurrentDB())
		}
		var queries atomic.Int32
		previous := db.QueryLogFunc
		db.QueryLogFunc = func(context.Context, time.Duration, string, *sql.Rows, error) { queries.Add(1) }
		t.Cleanup(func() { db.QueryLogFunc = previous })

		expectParents(t, grandchild, child, parent)
		if n := queries.Load(); n != 1 {
			t.Fatalf("%d queries, want 1", n)
		}
	})

	t.Run("should stop at soft-deleted parents unless paranoid is false", func(t *testing.T) {
		_, child, grandchild := family(t)
		testutil.Set(t, f.app, child, "deletedAt", types.NowDateTime())
		expectParents(t, grandchild)
	})
}
