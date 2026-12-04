package documents_test

import (
	"context"
	"encoding/base64"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// TestWithoutHooks covers Sequelize's hooks: false for a document update:
// neither the hooks before the save (the revision count) nor the reload of
// editors after it run, even for an actor that changes the state.
func TestWithoutHooks(t *testing.T) {
	f := setup(t)
	d := f.doc(t, f.open, f.member, "Doc", nil)
	before := f.find(t, "documents", d.Id).GetInt("revisionCount")
	f.stub.Reloaded = nil

	ctx := reqctx.WithActor(context.Background(), reqctx.Actor{UserID: f.member.Id, TeamID: f.team.Id})
	d.Set("state", base64.StdEncoding.EncodeToString([]byte("state")))
	if err := f.app.WithContext(documents.WithoutHooks(ctx)).Save(d); err != nil {
		t.Fatal(err)
	}
	if got := f.find(t, "documents", d.Id); got.GetInt("revisionCount") != before || got.GetString("state") == "" {
		t.Fatalf("revisionCount %d, want %d; state %q", got.GetInt("revisionCount"), before, got.GetString("state"))
	}
	if len(f.stub.Reloaded) != 0 {
		t.Fatalf("collaboration server reloaded %v", f.stub.Reloaded)
	}
}
