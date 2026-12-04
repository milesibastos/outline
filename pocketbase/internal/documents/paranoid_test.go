package documents_test

import (
	"context"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// Ports server/models/base/ParanoidModel.test.ts: the documents' update
// hook records who soft-deleted a document, and a restore clears it. Only
// documents have a deletedById column; templates share the table, but
// Outline's Template model has no such attribute, so they record nothing.
func TestParanoidModelDeletedByID(t *testing.T) {
	f := setup(t)
	as := func(user *core.Record) context.Context {
		return reqctx.WithActor(context.Background(), reqctx.Actor{UserID: user.Id, TeamID: f.team.Id})
	}
	save := func(t *testing.T, ctx context.Context, d *core.Record, deletedAt any) *core.Record {
		t.Helper()
		d.Set("deletedAt", deletedAt)
		if err := f.app.WithContext(ctx).Save(d); err != nil {
			t.Fatal(err)
		}
		return f.find(t, "documents", d.Id)
	}
	check := func(t *testing.T, d *core.Record, deleted bool, by string) {
		t.Helper()
		if (d.GetString("deletedAt") != "") != deleted || d.GetString("deletedById") != by {
			t.Fatalf("deletedAt %q, deletedById %q", d.GetString("deletedAt"), d.GetString("deletedById"))
		}
	}

	t.Run("should record the acting user on destroy", func(t *testing.T) {
		check(t, save(t, as(f.member), f.doc(t, f.open, f.member, "Doc", nil), types.NowDateTime()), true, f.member.Id)
	})
	t.Run("should clear the recorded user on restore", func(t *testing.T) {
		d := save(t, as(f.member), f.doc(t, f.open, f.member, "Doc", nil), types.NowDateTime())
		check(t, save(t, context.Background(), d, ""), false, "")
	})
	t.Run("should record nothing when the context is unauthenticated", func(t *testing.T) {
		check(t, save(t, context.Background(), f.doc(t, f.open, f.member, "Doc", nil), types.NowDateTime()), true, "")
	})
	t.Run("should ignore models without the column", func(t *testing.T) {
		d := f.doc(t, f.open, f.member, "Template", map[string]any{"template": true})
		check(t, save(t, as(f.member), d, types.NowDateTime()), true, "")
	})
}
