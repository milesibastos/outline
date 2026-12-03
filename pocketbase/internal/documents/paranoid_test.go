package documents_test

import (
	"context"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// Ports server/models/base/ParanoidModel.test.ts: the documents' update
// hook records who soft-deleted a document or template, and a restore
// clears it. No other soft-deleted collection has a deletedById column.
func TestParanoidModelDeletedByID(t *testing.T) {
	f := setup(t)
	as := func(user *core.Record) context.Context {
		return reqctx.WithActor(context.Background(), reqctx.Actor{UserID: user.Id, TeamID: f.team.Id})
	}
	save := func(t *testing.T, ctx context.Context, d *core.Record, deletedAt any) *core.Record {
		t.Helper()
		d.Set("deletedAt", deletedAt)
		if err := f.app.SaveWithContext(ctx, d); err != nil {
			t.Fatal(err)
		}
		return f.find(t, "documents", d.Id)
	}

	t.Run("should record the acting user on destroy", func(t *testing.T) {
		for _, d := range []*core.Record{
			f.doc(t, f.open, f.member, "Doc", nil),
			f.doc(t, f.open, f.member, "Template", map[string]any{"template": true}),
		} {
			d = save(t, as(f.member), d, types.NowDateTime())
			if d.GetString("deletedAt") == "" || d.GetString("deletedById") != f.member.Id {
				t.Fatalf("deletedAt %q, deletedById %q", d.GetString("deletedAt"), d.GetString("deletedById"))
			}
		}
	})
	t.Run("should clear the recorded user on restore", func(t *testing.T) {
		d := save(t, as(f.member), f.doc(t, f.open, f.member, "Doc", nil), types.NowDateTime())
		d = save(t, context.Background(), d, "")
		if d.GetString("deletedAt") != "" || d.GetString("deletedById") != "" {
			t.Fatalf("deletedAt %q, deletedById %q", d.GetString("deletedAt"), d.GetString("deletedById"))
		}
	})
	t.Run("should record nothing when the context is unauthenticated", func(t *testing.T) {
		d := save(t, context.Background(), f.doc(t, f.open, f.member, "Doc", nil), types.NowDateTime())
		if d.GetString("deletedAt") == "" || d.GetString("deletedById") != "" {
			t.Fatalf("deletedAt %q, deletedById %q", d.GetString("deletedAt"), d.GetString("deletedById"))
		}
	})
}
