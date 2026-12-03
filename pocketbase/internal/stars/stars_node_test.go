package stars_test

import (
	"net/http"
	"testing"
)

// Cases of server/routes/api/stars/stars.test.ts added after the port.
func TestStarsListNode(t *testing.T) {
	t.Run("should not return another user's starred draft", func(t *testing.T) {
		f := setup(t)
		f.doc(t, f.open, f.admin, nil)
		draft := f.draft(t, f.open, f.admin)
		f.star(t, f.member, draft, "a")

		data := f.as(t, f.member).Post("/api/stars.list", nil).Expect(t, http.StatusOK).Data()
		if got := ids(data["documents"]); len(got) != 0 {
			t.Fatalf("expected no documents, got %v", got)
		}
	})
}
