package shares_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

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

	p, err := shares.LoadPublic(app, share.Id, "", "")
	if err != nil || p.Document.Id != doc.Id || p.Collection.Id != c.Id {
		t.Fatalf("unexpected share %v, %v", p, err)
	}
	if _, err := shares.LoadPublic(app, "handbook", "", ""); status(err) != http.StatusBadRequest {
		t.Fatalf("expected a urlId without a team refused, got %v", err)
	}
	if _, err := shares.LoadPublic(app, "handbook", team.Id, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := shares.LoadPublic(app, share.Id, "other", ""); status(err) != http.StatusNotFound {
		t.Fatalf("expected another team's share not found, got %v", err)
	}

	testutil.Set(t, app, c, "sharing", false)
	if _, err := shares.LoadPublic(app, share.Id, "", ""); status(err) != http.StatusForbidden {
		t.Fatalf("expected a collection without sharing refused, got %v", err)
	}
	testutil.Set(t, app, c, "sharing", true)
	testutil.Set(t, app, share, "expiresAt", types.NowDateTime().Add(-time.Minute))
	if _, err := shares.LoadPublic(app, share.Id, "", ""); status(err) != http.StatusNotFound {
		t.Fatalf("expected an expired share not found, got %v", err)
	}
	testutil.Set(t, app, share, "expiresAt", "")
	testutil.Set(t, app, doc, "importId", "00000000-0000-4000-8000-000000000001")
	testutil.Set(t, app, doc, "sourceMetadata", map[string]any{"trial": true})
	if _, err := shares.LoadPublic(app, share.Id, "", ""); status(err) != http.StatusPaymentRequired {
		t.Fatalf("expected a trial import's share to need payment, got %v", err)
	}
	testutil.Set(t, app, doc, "importId", "")
	testutil.Set(t, app, doc, "archivedAt", types.NowDateTime())
	if _, err := shares.LoadPublic(app, share.Id, "", ""); status(err) != http.StatusNotFound {
		t.Fatalf("expected an archived document's share not found, got %v", err)
	}
}

func TestLoadPublicDocument(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	user := testutil.User(t, app, team, "user@acme.test", "admin")
	c := testutil.Collection(t, app, user, "Open", "read_write")
	testutil.Set(t, app, c, "sharing", true)
	doc := testutil.Document(t, app, c, user, "Doc", nil)
	child := testutil.Document(t, app, c, user, "Child", map[string]any{"parentDocumentId": doc.Id})
	other := testutil.Document(t, app, c, user, "Other", nil)
	testutil.Set(t, app, c, "documentStructure", []map[string]any{
		{"id": doc.Id, "children": []map[string]any{{"id": child.Id, "children": []any{}}}},
		{"id": other.Id, "children": []any{}},
	})
	share := testutil.Save(t, app, "shares", map[string]any{
		"teamId": team.Id, "userId": user.Id, "documentId": doc.Id, "published": true,
	})

	// The shared document by its urlId.
	if p, err := shares.LoadPublic(app, share.Id, "", doc.GetString("urlId")); err != nil || p.Document.Id != doc.Id {
		t.Fatalf("unexpected share %v, %v", p, err)
	}

	// A child is only shared with includeChildDocuments.
	if _, err := shares.LoadPublic(app, share.Id, "", child.Id); status(err) != http.StatusForbidden {
		t.Fatalf("expected a child refused, got %v", err)
	}
	testutil.Set(t, app, share, "includeChildDocuments", true)
	if p, err := shares.LoadPublic(app, share.Id, "", child.Id); err != nil || p.Document.Id != child.Id {
		t.Fatalf("unexpected child %v, %v", p, err)
	}
	if _, err := shares.LoadPublic(app, share.Id, "", other.Id); status(err) != http.StatusForbidden {
		t.Fatalf("expected a document outside the tree refused, got %v", err)
	}
	if _, err := shares.LoadPublic(app, share.Id, "", "invalid"); status(err) != http.StatusNotFound {
		t.Fatalf("expected a missing document not found, got %v", err)
	}
}

// A shared draft is not in a collection's tree, but its own slug names it,
// as its id does.
func TestLoadPublicSharedDraftBySlug(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	user := testutil.User(t, app, team, "user@acme.test", "admin")
	doc := testutil.Document(t, app, nil, user, "Draft", map[string]any{"publishedAt": ""})
	share := testutil.Save(t, app, "shares", map[string]any{
		"teamId": team.Id, "userId": user.Id, "documentId": doc.Id, "published": true, "includeChildDocuments": true,
	})
	for _, id := range []string{doc.Id, "draft-" + doc.GetString("urlId")} {
		if p, err := shares.LoadPublic(app, share.Id, "", id); err != nil || p.Document.Id != doc.Id {
			t.Fatalf("%s: unexpected share %v, %v", id, p, err)
		}
	}

	// A draft in a collection is not in its tree either, and another draft
	// is still refused.
	c := testutil.Collection(t, app, user, "Open", "read_write")
	testutil.Set(t, app, c, "sharing", true)
	inCollection := testutil.Document(t, app, c, user, "Draft in a collection", map[string]any{"publishedAt": ""})
	other := testutil.Document(t, app, c, user, "Other draft", map[string]any{"publishedAt": ""})
	share = testutil.Save(t, app, "shares", map[string]any{
		"teamId": team.Id, "userId": user.Id, "documentId": inCollection.Id, "published": true, "includeChildDocuments": true,
	})
	slug := "draft-" + inCollection.GetString("urlId")
	if p, err := shares.LoadPublic(app, share.Id, "", slug); err != nil || p.Document.Id != inCollection.Id {
		t.Fatalf("%s: unexpected share %v, %v", slug, p, err)
	}
	if _, err := shares.LoadPublic(app, share.Id, "", "other-"+other.GetString("urlId")); status(err) != http.StatusForbidden {
		t.Fatalf("expected another draft refused, got %v", err)
	}
}
