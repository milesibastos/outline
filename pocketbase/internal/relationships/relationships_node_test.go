package relationships_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Cases of server/routes/api/relationships/relationships.test.ts added
// after the port.
func TestRelationshipsListNode(t *testing.T) {
	t.Run("should not return another user's draft", func(t *testing.T) {
		f := setup(t)
		draft := testutil.Document(t, f.app, f.open, f.admin, "Draft", map[string]any{"publishedAt": ""})
		f.link(t, f.docs[0], draft, "backlink")

		data := f.as(t, f.user).Post("/api/relationships.list", map[string]any{"documentId": f.docs[0].Id}).Expect(t, http.StatusOK).Data()
		if got := ids(data["documents"].([]any)); slices.Contains(got, draft.Id) {
			t.Fatalf("expected the draft left out, got %v", got)
		}
	})
}
