package documents_test

// These tests port the documents.drafts, documents.archived,
// documents.deleted and documents.viewed tests of
// server/routes/api/documents/documents.test.ts. Each subtest is named after
// the Node test it ports.

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

func expectLen(t *testing.T, res testutil.Response, n int) []map[string]any {
	t.Helper()
	data := res.Expect(t, http.StatusOK).List()
	if len(data) != n {
		t.Fatalf("expected %d results, got %d: %v", n, len(data), titles(data))
	}
	return data
}

// abilities returns the abilities of the response's ith policy.
func abilities(res testutil.Response, i int) map[string]any {
	policies, _ := res.JSON["policies"].([]any)
	if i >= len(policies) {
		return nil
	}
	a, _ := policies[i].(map[string]any)["abilities"].(map[string]any)
	return a
}

func listIDs(data []map[string]any) []string {
	out := make([]string, len(data))
	for i, item := range data {
		out[i], _ = item["id"].(string)
	}
	return out
}

func TestNodeDocumentsDrafts(t *testing.T) {
	f := setup(t)

	t.Run("should fail for invalid collectionId", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.buildDraftDocument(t, user, nil)
		f.as(t, user).Post("/api/documents.drafts", map[string]any{"collectionId": "invalid"}).
			ExpectError(t, http.StatusBadRequest, "collectionId: Invalid UUID")
	})

	t.Run("should fail for invalid dateFilter", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.buildDraftDocument(t, user, nil)
		f.as(t, user).Post("/api/documents.drafts", map[string]any{"dateFilter": "invalid"}).
			ExpectError(t, http.StatusBadRequest, "dateFilter: Invalid input")
	})

	t.Run("should return unpublished documents", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.buildDraftDocument(t, user, nil)
		expectLen(t, f.as(t, user).Post("/api/documents.drafts", nil), 1)
	})

	t.Run("should return drafts, including ones without collectionIds", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.buildDraftDocument(t, user, nil)
		f.buildDraftDocument(t, user, map[string]any{"title": "draft title", "collectionId": nil})
		expectLen(t, f.as(t, user).Post("/api/documents.drafts", nil), 2)
	})

	t.Run("should only return drafts in the given collection", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c := f.buildCollection(t, user, "read_write", "")
		d := f.buildDraftDocument(t, user, map[string]any{"collectionId": c.Id})
		f.buildDraftDocument(t, user, map[string]any{"collectionId": nil})
		data := expectLen(t, f.as(t, user).Post("/api/documents.drafts", map[string]any{"collectionId": c.Id}), 1)
		if data[0]["id"] != d.Id {
			t.Fatalf("expected %s, got %v", d.Id, data[0]["id"])
		}
	})

	t.Run("should not return drafts in private collections not a member of", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c := f.buildCollection(t, f.buildUser(t, f.teamOf(t, user), ""), "", "")
		f.buildDraftDocument(t, user, map[string]any{"collectionId": c.Id})
		expectLen(t, f.as(t, user).Post("/api/documents.drafts", nil), 0)
	})
}

func TestNodeDocumentsArchived(t *testing.T) {
	f := setup(t)

	t.Run("should return archived documents in a given collection", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		team := f.teamOf(t, user)
		first := f.buildCollection(t, f.buildUser(t, team, ""), "read_write", "")
		second := f.buildCollection(t, f.buildUser(t, team, ""), "read_write", "")
		inFirst := f.buildDocument(t, user, map[string]any{"collectionId": first.Id})
		inSecond := f.buildDocument(t, user, map[string]any{"collectionId": second.Id})
		f.archive(t, inFirst, user)
		f.archive(t, inSecond, user)

		data := expectLen(t, f.as(t, user).Post("/api/documents.archived", map[string]any{"collectionId": first.Id}), 1)
		if data[0]["id"] != inFirst.Id || data[0]["archivedAt"] == nil {
			t.Fatalf("unexpected result %v", data[0])
		}
	})

	t.Run("should return archived documents in all user collections", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		team := f.teamOf(t, user)
		for range 2 {
			c := f.buildCollection(t, f.buildUser(t, team, ""), "read_write", "")
			f.archive(t, f.buildDocument(t, user, map[string]any{"collectionId": c.Id}), user)
		}
		expectLen(t, f.as(t, user).Post("/api/documents.archived", nil), 2)
	})

	t.Run("should return archived documents", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.archive(t, f.buildDocument(t, user, nil), user)
		expectLen(t, f.as(t, user).Post("/api/documents.archived", nil), 1)
	})

	t.Run("should not return deleted documents", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.destroy(t, f.buildDocument(t, user, nil), user)
		expectLen(t, f.as(t, user).Post("/api/documents.archived", nil), 0)
	})

	t.Run("should not return documents in private collections not a member of", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		owner := f.buildUser(t, f.teamOf(t, user), "")
		c := f.buildCollection(t, owner, "", "")
		f.archive(t, f.buildDocument(t, owner, map[string]any{"collectionId": c.Id}), owner)
		expectLen(t, f.as(t, user).Post("/api/documents.archived", nil), 0)
	})

	t.Run("should require member", func(t *testing.T) {
		f.as(t, f.buildUser(t, nil, "viewer")).Post("/api/documents.archived", nil).Expect(t, http.StatusForbidden)
	})

	t.Run("should require authentication", func(t *testing.T) {
		f.as(t, nil).Post("/api/documents.archived", nil).Expect(t, http.StatusUnauthorized)
	})
}

func TestNodeDocumentsDeleted(t *testing.T) {
	f := setup(t)

	expectTrashAbilities := func(t *testing.T, res testutil.Response, permanentDelete bool) {
		t.Helper()
		a := abilities(res, 0)
		if a["delete"] != false || a["restore"] != true || a["permanentDelete"] != permanentDelete {
			t.Fatalf("unexpected abilities %v", a)
		}
	}

	t.Run("should return deleted documents", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.destroy(t, f.buildDocument(t, user, nil), user)
		res := f.as(t, user).Post("/api/documents.deleted", nil)
		expectLen(t, res, 1)
		expectTrashAbilities(t, res, false)
	})

	t.Run("should return deleted documents, including users drafts without collection", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		user2 := f.buildUser(t, nil, "")
		document := f.buildDocument(t, user, nil)
		draft := f.buildDraftDocument(t, user, map[string]any{"collectionId": nil})
		otherDraft := f.buildDraftDocument(t, user2, map[string]any{"collectionId": nil, "teamId": user.GetString("teamId")})
		f.destroy(t, document, user)
		f.destroy(t, draft, user)
		f.destroy(t, otherDraft, user2)
		res := f.as(t, user).Post("/api/documents.deleted", nil)
		expectLen(t, res, 2)
		expectTrashAbilities(t, res, false)
	})

	t.Run("should return deleted documents with permanent delete abilities for admin users", func(t *testing.T) {
		admin := f.buildUser(t, nil, "admin")
		f.destroy(t, f.buildDocument(t, admin, nil), admin)
		res := f.as(t, admin).Post("/api/documents.deleted", nil)
		expectLen(t, res, 1)
		expectTrashAbilities(t, res, true)
	})

	t.Run("should not return documents in private collections not a member of", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		owner := f.buildUser(t, f.teamOf(t, user), "")
		c := f.buildCollection(t, owner, "", "")
		f.destroy(t, f.buildDocument(t, owner, map[string]any{"collectionId": c.Id}), user)
		expectLen(t, f.as(t, user).Post("/api/documents.deleted", nil), 0)
	})

	t.Run("should filter documents by the user that deleted them", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		other := f.buildUser(t, f.teamOf(t, user), "")
		c := f.buildCollection(t, user, "read_write", "")
		document := f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		otherDocument := f.buildDocument(t, other, map[string]any{"collectionId": c.Id})
		f.destroy(t, document, user)
		f.destroy(t, otherDocument, other)

		by := func(u string) map[string]any {
			return map[string]any{"filters": []any{map[string]any{"field": "deletedById", "operator": "eq", "value": u}}}
		}
		data := expectLen(t, f.as(t, user).Post("/api/documents.deleted", by(user.Id)), 1)
		if data[0]["id"] != document.Id || data[0]["updatedBy"].(map[string]any)["id"] != user.Id {
			t.Fatalf("unexpected result %v", data[0])
		}
		data = expectLen(t, f.as(t, user).Post("/api/documents.deleted", by(other.Id)), 1)
		if data[0]["id"] != otherDocument.Id {
			t.Fatalf("unexpected result %v", data[0])
		}
	})

	t.Run("should record the deleting user on nested documents", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		other := f.buildUser(t, f.teamOf(t, user), "")
		c := f.buildCollection(t, user, "read_write", "")
		document := f.buildDocument(t, other, map[string]any{"collectionId": c.Id})
		child := f.buildDocument(t, other, map[string]any{"collectionId": c.Id, "parentDocumentId": document.Id})
		f.destroy(t, document, user)

		child = f.find(t, "documents", child.Id)
		if child.GetString("deletedById") != user.Id || child.GetString("lastModifiedById") != other.Id {
			t.Fatalf("unexpected child %v", child)
		}
		data := expectLen(t, f.as(t, user).Post("/api/documents.deleted", map[string]any{
			"filters": []any{map[string]any{"field": "deletedById", "operator": "eq", "value": user.Id}},
		}), 2)
		deletedBy := data[0]["deletedBy"].(map[string]any)
		if deletedBy["id"] != user.Id || deletedBy["name"] != user.GetString("name") {
			t.Fatalf("unexpected deletedBy %v", deletedBy)
		}
	})

	t.Run("should present the deleting user on a single document", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c := f.buildCollection(t, user, "read_write", "")
		document := f.buildDocument(t, f.buildUser(t, f.teamOf(t, user), ""), map[string]any{"collectionId": c.Id})
		f.destroy(t, document, user)
		deletedBy := f.as(t, user).Post("/api/documents.info", map[string]any{"id": document.Id}).Expect(t, http.StatusOK).Data()["deletedBy"].(map[string]any)
		if deletedBy["id"] != user.Id || deletedBy["name"] != user.GetString("name") {
			t.Fatalf("unexpected deletedBy %v", deletedBy)
		}
	})

	t.Run("should not present a deleting user on an active document", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		document := f.buildDocument(t, user, nil)
		data := f.as(t, user).Post("/api/documents.info", map[string]any{"id": document.Id}).Expect(t, http.StatusOK).Data()
		if _, ok := data["deletedBy"]; ok {
			t.Fatalf("expected no deletedBy, got %v", data["deletedBy"])
		}
	})

	t.Run("should reject filters on fields outside the allowlist", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		f.as(t, user).Post("/api/documents.deleted", map[string]any{
			"filters": []any{map[string]any{"field": "title", "operator": "eq", "value": "secret"}},
		}).Expect(t, http.StatusBadRequest)
	})

	t.Run("should filter documents by date deleted", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c := f.buildCollection(t, user, "read_write", "")
		document := f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		f.destroy(t, document, user)
		f.setColumns(t, f.find(t, "documents", document.Id), map[string]any{"deletedAt": ago(10)})

		since := func(d string) map[string]any {
			return map[string]any{"filters": []any{map[string]any{"field": "deletedAt", "operator": "gte", "value": d}}}
		}
		expectLen(t, f.as(t, user).Post("/api/documents.deleted", since("-P1D")), 0)
		expectLen(t, f.as(t, user).Post("/api/documents.deleted", since("-P1M")), 1)
	})

	t.Run("should not return deleted drafts created by other collection members", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		other := f.buildUser(t, f.teamOf(t, user), "")
		c := f.buildCollection(t, user, "read_write", "")
		ownDraft := f.buildDraftDocument(t, user, map[string]any{"collectionId": c.Id})
		otherDraft := f.buildDraftDocument(t, other, map[string]any{"collectionId": c.Id})
		otherDocument := f.buildDocument(t, other, map[string]any{"collectionId": c.Id})
		f.destroy(t, ownDraft, user)
		f.destroy(t, otherDraft, other)
		f.destroy(t, otherDocument, other)

		ids := listIDs(expectLen(t, f.as(t, user).Post("/api/documents.deleted", nil), 2))
		if !slices.Contains(ids, ownDraft.Id) || !slices.Contains(ids, otherDocument.Id) || slices.Contains(ids, otherDraft.Id) {
			t.Fatalf("unexpected ids %v", ids)
		}
	})

	t.Run("should return deleted drafts the user has a direct membership on", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		other := f.buildUser(t, f.teamOf(t, user), "")
		c := f.buildCollection(t, user, "read_write", "")
		shared := f.buildDraftDocument(t, other, map[string]any{"collectionId": c.Id})
		f.documentMembership(t, shared, user, other, "read_write")
		f.destroy(t, shared, other)
		if data := expectLen(t, f.as(t, user).Post("/api/documents.deleted", nil), 1); data[0]["id"] != shared.Id {
			t.Fatalf("unexpected result %v", data[0])
		}
	})

	t.Run("should return deleted drafts shared with a group of the user", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		other := f.buildUser(t, f.teamOf(t, user), "")
		group := f.buildGroup(t, other, user)
		c := f.buildCollection(t, user, "read_write", "")
		shared := f.buildDraftDocument(t, other, map[string]any{"collectionId": c.Id})
		f.documentMembership(t, shared, group, other, "read_write")
		f.destroy(t, shared, other)
		if data := expectLen(t, f.as(t, user).Post("/api/documents.deleted", nil), 1); data[0]["id"] != shared.Id {
			t.Fatalf("unexpected result %v", data[0])
		}
	})

	t.Run("should require member", func(t *testing.T) {
		f.as(t, f.buildUser(t, nil, "viewer")).Post("/api/documents.deleted", nil).Expect(t, http.StatusForbidden)
	})

	t.Run("should require authentication", func(t *testing.T) {
		f.as(t, nil).Post("/api/documents.deleted", nil).Expect(t, http.StatusUnauthorized)
	})
}

func TestNodeDocumentsViewed(t *testing.T) {
	f := setup(t)

	viewedIDs := func(t *testing.T, client *testutil.Client, body map[string]any) []string {
		t.Helper()
		return listIDs(client.Post("/api/documents.viewed", body).Expect(t, http.StatusOK).List())
	}

	t.Run("should reject sorting by a document column", func(t *testing.T) {
		f.as(t, f.buildUser(t, nil, "")).Post("/api/documents.viewed", map[string]any{"sort": "title"}).Expect(t, http.StatusBadRequest)
	})

	t.Run("should return empty result if no views", func(t *testing.T) {
		expectLen(t, f.as(t, f.buildUser(t, nil, "")).Post("/api/documents.viewed", nil), 0)
	})

	t.Run("should return recently viewed documents", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, nil)
		f.view(t, d, user, nil)
		res := f.as(t, user).Post("/api/documents.viewed", nil)
		if data := expectLen(t, res, 1); data[0]["id"] != d.Id || abilities(res, 0)["update"] != true {
			t.Fatalf("unexpected result %v %v", data[0], res.JSON["policies"])
		}
	})

	t.Run("should paginate in view order and skip deleted documents", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		var docs []string
		for i := range 4 {
			d := f.buildDocument(t, user, nil)
			docs = append(docs, d.Id)
			v := f.view(t, d, user, nil)
			f.setColumns(t, v, map[string]any{"updatedAt": types.NowDateTime().Add(-time.Duration(i) * time.Second)})
		}
		f.setColumns(t, f.find(t, "documents", docs[1]), map[string]any{"deletedAt": types.NowDateTime()})

		client := f.as(t, user)
		if got := viewedIDs(t, client, map[string]any{"limit": 2}); !slices.Equal(got, []string{docs[0], docs[2]}) {
			t.Fatalf("unexpected first page %v", got)
		}
		if got := viewedIDs(t, client, map[string]any{"limit": 2, "offset": 2}); !slices.Equal(got, []string{docs[3]}) {
			t.Fatalf("unexpected second page %v", got)
		}
	})

	t.Run("should not return recently viewed but deleted documents", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDocument(t, user, nil)
		f.view(t, d, user, nil)
		f.setColumns(t, d, map[string]any{"deletedAt": types.NowDateTime()})
		expectLen(t, f.as(t, user).Post("/api/documents.viewed", nil), 0)
	})

	t.Run("should not return recently viewed documents in collection not a member of", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c := f.buildCollection(t, user, "", "")
		d := f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		f.view(t, d, user, nil)
		if _, err := f.app.DB().NewQuery("DELETE FROM user_permissions WHERE userId = {:u} AND outlineCollectionId = {:c}").
			Bind(map[string]any{"u": user.Id, "c": c.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
		expectLen(t, f.as(t, user).Post("/api/documents.viewed", nil), 0)
	})

	t.Run("should not return viewed drafts created by other collection members", func(t *testing.T) {
		owner := f.buildUser(t, nil, "")
		user := f.buildUser(t, f.teamOf(t, owner), "")
		d := f.buildDocument(t, owner, nil)
		f.view(t, d, user, nil)
		testutil.Set(t, f.app, d, "publishedAt", "")
		expectLen(t, f.as(t, user).Post("/api/documents.viewed", nil), 0)
	})

	t.Run("should return viewed drafts created by the user", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDraftDocument(t, user, nil)
		f.view(t, d, user, nil)
		if got := viewedIDs(t, f.as(t, user), nil); !slices.Equal(got, []string{d.Id}) {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should return viewed documents shared directly with the user", func(t *testing.T) {
		owner := f.buildUser(t, nil, "")
		user := f.buildUser(t, f.teamOf(t, owner), "")
		c := f.buildCollection(t, owner, "", "")
		d := f.buildDocument(t, owner, map[string]any{"collectionId": c.Id})
		f.documentMembership(t, d, user, owner, "read")
		f.view(t, d, user, nil)
		if got := viewedIDs(t, f.as(t, user), nil); !slices.Equal(got, []string{d.Id}) {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should return viewed documents shared with a group of the user", func(t *testing.T) {
		owner := f.buildUser(t, nil, "")
		user := f.buildUser(t, f.teamOf(t, owner), "")
		group := f.buildGroup(t, owner, user)
		c := f.buildCollection(t, owner, "", "")
		d := f.buildDocument(t, owner, map[string]any{"collectionId": c.Id})
		f.documentMembership(t, d, group, owner, "read")
		f.view(t, d, user, nil)
		if got := viewedIDs(t, f.as(t, user), nil); !slices.Equal(got, []string{d.Id}) {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should return viewed drafts shared with a group of the user", func(t *testing.T) {
		owner := f.buildUser(t, nil, "")
		user := f.buildUser(t, f.teamOf(t, owner), "")
		group := f.buildGroup(t, owner, user)
		d := f.buildDraftDocument(t, owner, nil)
		f.documentMembership(t, d, group, owner, "read")
		f.view(t, d, user, nil)
		if got := viewedIDs(t, f.as(t, user), nil); !slices.Equal(got, []string{d.Id}) {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should return viewed documents shared with a guest", func(t *testing.T) {
		owner := f.buildUser(t, nil, "")
		guest := f.buildUser(t, f.teamOf(t, owner), "guest")
		d := f.buildDocument(t, owner, nil)
		f.documentMembership(t, d, guest, owner, "read")
		f.view(t, d, guest, nil)
		if got := viewedIDs(t, f.as(t, guest), nil); !slices.Equal(got, []string{d.Id}) {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should return viewed drafts with no collection", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDraftDocument(t, user, map[string]any{"collectionId": nil})
		f.view(t, d, user, nil)
		if got := viewedIDs(t, f.as(t, user), nil); !slices.Equal(got, []string{d.Id}) {
			t.Fatalf("unexpected results %v", got)
		}
	})

	t.Run("should not return drafts with no collection created by another user", func(t *testing.T) {
		owner := f.buildUser(t, nil, "")
		user := f.buildUser(t, f.teamOf(t, owner), "")
		d := f.buildDraftDocument(t, owner, map[string]any{"collectionId": nil})
		f.view(t, d, user, nil)
		expectLen(t, f.as(t, user).Post("/api/documents.viewed", nil), 0)
	})

	t.Run("should require authentication", func(t *testing.T) {
		f.as(t, nil).Post("/api/documents.viewed", nil).ExpectError(t, http.StatusUnauthorized, "Authentication required")
	})
}
