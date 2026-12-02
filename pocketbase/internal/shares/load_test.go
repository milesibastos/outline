package shares_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/shares"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func status(err error) int {
	var ae *api.Error
	if errors.As(err, &ae) {
		return ae.Status
	}
	if err == nil {
		return http.StatusOK
	}
	return http.StatusInternalServerError
}

func TestLoadPublic(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	user := testutil.User(t, app, team, "user@acme.test", "admin")
	c := testutil.Collection(t, app, user, "Open", "read_write")
	testutil.Set(t, app, c, "sharing", true)
	doc := testutil.Document(t, app, c, user, "Doc", nil)
	share := testutil.Save(t, app, "shares", map[string]any{
		"teamId": team.Id, "userId": user.Id, "documentId": doc.Id, "published": true, "urlId": "handbook",
	})

	p, err := shares.LoadPublic(app, share.Id, "")
	if err != nil || p.Document.Id != doc.Id || p.Collection.Id != c.Id {
		t.Fatalf("unexpected share %v, %v", p, err)
	}
	if _, err := shares.LoadPublic(app, "handbook", ""); status(err) != http.StatusBadRequest {
		t.Fatalf("expected a urlId without a team refused, got %v", err)
	}
	if _, err := shares.LoadPublic(app, "handbook", team.Id); err != nil {
		t.Fatal(err)
	}
	if _, err := shares.LoadPublic(app, share.Id, "other"); status(err) != http.StatusNotFound {
		t.Fatalf("expected another team's share not found, got %v", err)
	}

	testutil.Set(t, app, c, "sharing", false)
	if _, err := shares.LoadPublic(app, share.Id, ""); status(err) != http.StatusForbidden {
		t.Fatalf("expected a collection without sharing refused, got %v", err)
	}
	testutil.Set(t, app, c, "sharing", true)
	testutil.Set(t, app, share, "expiresAt", types.NowDateTime().Add(-time.Minute))
	if _, err := shares.LoadPublic(app, share.Id, ""); status(err) != http.StatusNotFound {
		t.Fatalf("expected an expired share not found, got %v", err)
	}
	testutil.Set(t, app, share, "expiresAt", "")
	testutil.Set(t, app, doc, "importId", "00000000-0000-4000-8000-000000000001")
	testutil.Set(t, app, doc, "sourceMetadata", map[string]any{"trial": true})
	if _, err := shares.LoadPublic(app, share.Id, ""); status(err) != http.StatusPaymentRequired {
		t.Fatalf("expected a trial import's share to need payment, got %v", err)
	}
	testutil.Set(t, app, doc, "importId", "")
	testutil.Set(t, app, doc, "archivedAt", types.NowDateTime())
	if _, err := shares.LoadPublic(app, share.Id, ""); status(err) != http.StatusNotFound {
		t.Fatalf("expected an archived document's share not found, got %v", err)
	}
}
