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

	"github.com/pocketbase/dbx"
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

// abilities returns the abilities of the response's first policy.
func abilities(res testutil.Response) map[string]any {
	policies, _ := res.JSON["policies"].([]any)
	if len(policies) == 0 {
		return nil
	}
	a, _ := policies[0].(map[string]any)["abilities"].(map[string]any)
	return a
}

// pluck returns the key of each item.
func pluck(items []map[string]any, key string) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i], _ = it[key].(string)
	}
	return out
}

func listIDs(data []map[string]any) []string { return pluck(data, "id") }

// expectSameIDs fails unless got and want hold the same ids, in any order.
func expectSameIDs(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(sorted(got), sorted(want)) {
		t.Fatalf("expected %v, got %v", want, got)
	}
}

// cond is a filter condition.
func cond(field, operator string, value any) map[string]any {
	return map[string]any{"field": field, "operator": operator, "value": value}
}

func eq(field string, value any) map[string]any { return cond(field, "eq", value) }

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

	// DateFilterSchema's union is optional, not nullable: zod refuses null,
	// "" and other types as it refuses an unknown value.
	t.Run("should fail for an empty, null or non-string dateFilter", func(t *testing.T) {
		client := f.as(t, f.buildUser(t, nil, ""))
		for _, v := range []any{"", nil, 1} {
			client.Post("/api/documents.drafts", map[string]any{"dateFilter": v}).
				ExpectError(t, http.StatusBadRequest, "dateFilter: Invalid input")
			client.Post("/api/documents.search", map[string]any{"query": "x", "dateFilter": v}).
				ExpectError(t, http.StatusBadRequest, "dateFilter: Invalid input")
		}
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
		c := f.buildCollection(t, f.teammate(t, user, ""), "", "")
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
		owner := f.teammate(t, user, "")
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
		a := abilities(res)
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
		owner := f.teammate(t, user, "")
		c := f.buildCollection(t, owner, "", "")
		f.destroy(t, f.buildDocument(t, owner, map[string]any{"collectionId": c.Id}), user)
		expectLen(t, f.as(t, user).Post("/api/documents.deleted", nil), 0)
	})

	t.Run("should filter documents by the user that deleted them", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		other := f.teammate(t, user, "")
		c := f.buildCollection(t, user, "read_write", "")
		document := f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		otherDocument := f.buildDocument(t, other, map[string]any{"collectionId": c.Id})
		f.destroy(t, document, user)
		f.destroy(t, otherDocument, other)

		by := func(u string) map[string]any {
			return map[string]any{"filters": []any{eq("deletedById", u)}}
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
		other := f.teammate(t, user, "")
		c := f.buildCollection(t, user, "read_write", "")
		document := f.buildDocument(t, other, map[string]any{"collectionId": c.Id})
		child := f.buildDocument(t, other, map[string]any{"collectionId": c.Id, "parentDocumentId": document.Id})
		f.destroy(t, document, user)

		child = f.find(t, "documents", child.Id)
		if child.GetString("deletedById") != user.Id || child.GetString("lastModifiedById") != other.Id {
			t.Fatalf("unexpected child %v", child)
		}
		data := expectLen(t, f.as(t, user).Post("/api/documents.deleted", map[string]any{
			"filters": []any{eq("deletedById", user.Id)},
		}), 2)
		deletedBy := data[0]["deletedBy"].(map[string]any)
		if deletedBy["id"] != user.Id || deletedBy["name"] != user.GetString("name") {
			t.Fatalf("unexpected deletedBy %v", deletedBy)
		}
	})

	t.Run("should present the deleting user on a single document", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c := f.buildCollection(t, user, "read_write", "")
		document := f.buildDocument(t, f.teammate(t, user, ""), map[string]any{"collectionId": c.Id})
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
			"filters": []any{eq("title", "secret")},
		}).Expect(t, http.StatusBadRequest)
	})

	t.Run("should filter documents by date deleted", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c := f.buildCollection(t, user, "read_write", "")
		document := f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		f.destroy(t, document, user)
		f.setColumns(t, f.find(t, "documents", document.Id), map[string]any{"deletedAt": ago(10)})

		since := func(d string) map[string]any {
			return map[string]any{"filters": []any{cond("deletedAt", "gte", d)}}
		}
		expectLen(t, f.as(t, user).Post("/api/documents.deleted", since("-P1D")), 0)
		expectLen(t, f.as(t, user).Post("/api/documents.deleted", since("-P1M")), 1)
	})

	t.Run("should not return deleted drafts created by other collection members", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		other := f.teammate(t, user, "")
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
		other := f.teammate(t, user, "")
		c := f.buildCollection(t, user, "read_write", "")
		shared := f.buildDraftDocument(t, other, map[string]any{"collectionId": c.Id})
		f.membership(t, shared, user, other, "read_write")
		f.destroy(t, shared, other)
		if data := expectLen(t, f.as(t, user).Post("/api/documents.deleted", nil), 1); data[0]["id"] != shared.Id {
			t.Fatalf("unexpected result %v", data[0])
		}
	})

	t.Run("should return deleted drafts shared with a group of the user", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		other := f.teammate(t, user, "")
		group := f.buildGroup(t, other, user)
		c := f.buildCollection(t, user, "read_write", "")
		shared := f.buildDraftDocument(t, other, map[string]any{"collectionId": c.Id})
		f.membership(t, shared, group, other, "read_write")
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
		f.view(t, d, user)
		res := f.as(t, user).Post("/api/documents.viewed", nil)
		if data := expectLen(t, res, 1); data[0]["id"] != d.Id || abilities(res)["update"] != true {
			t.Fatalf("unexpected result %v %v", data[0], res.JSON["policies"])
		}
	})

	t.Run("should paginate in view order and skip deleted documents", func(t *testing.T) {
		user := f.buildUser(t, nil, "")

		// The views are a second apart from one instant, however long
		// building each document takes.
		viewedAt := types.NowDateTime()
		var docs []string
		for i := range 4 {
			d := f.buildDocument(t, user, nil)
			docs = append(docs, d.Id)
			v := f.view(t, d, user)
			f.setColumns(t, v, map[string]any{"updatedAt": viewedAt.Add(-time.Duration(i) * time.Second)})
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
		f.view(t, d, user)
		f.setColumns(t, d, map[string]any{"deletedAt": types.NowDateTime()})
		expectLen(t, f.as(t, user).Post("/api/documents.viewed", nil), 0)
	})

	t.Run("should not return recently viewed documents in collection not a member of", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		c := f.buildCollection(t, user, "", "")
		d := f.buildDocument(t, user, map[string]any{"collectionId": c.Id})
		f.view(t, d, user)
		if _, err := f.app.DB().Delete("user_permissions", dbx.HashExp{"userId": user.Id, "outlineCollectionId": c.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
		expectLen(t, f.as(t, user).Post("/api/documents.viewed", nil), 0)
	})

	t.Run("should not return viewed drafts created by other collection members", func(t *testing.T) {
		owner := f.buildUser(t, nil, "")
		user := f.teammate(t, owner, "")
		d := f.buildDocument(t, owner, nil)
		f.view(t, d, user)
		testutil.Set(t, f.app, d, "publishedAt", "")
		expectLen(t, f.as(t, user).Post("/api/documents.viewed", nil), 0)
	})

	t.Run("should return viewed drafts created by the user", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDraftDocument(t, user, nil)
		f.view(t, d, user)
		expectSameIDs(t, viewedIDs(t, f.as(t, user), nil), d.Id)
	})

	t.Run("should return viewed documents shared directly with the user", func(t *testing.T) {
		owner := f.buildUser(t, nil, "")
		user := f.teammate(t, owner, "")
		c := f.buildCollection(t, owner, "", "")
		d := f.buildDocument(t, owner, map[string]any{"collectionId": c.Id})
		f.membership(t, d, user, owner, "read")
		f.view(t, d, user)
		expectSameIDs(t, viewedIDs(t, f.as(t, user), nil), d.Id)
	})

	t.Run("should return viewed documents shared with a group of the user", func(t *testing.T) {
		owner := f.buildUser(t, nil, "")
		user := f.teammate(t, owner, "")
		group := f.buildGroup(t, owner, user)
		c := f.buildCollection(t, owner, "", "")
		d := f.buildDocument(t, owner, map[string]any{"collectionId": c.Id})
		f.membership(t, d, group, owner, "read")
		f.view(t, d, user)
		expectSameIDs(t, viewedIDs(t, f.as(t, user), nil), d.Id)
	})

	t.Run("should return viewed drafts shared with a group of the user", func(t *testing.T) {
		owner := f.buildUser(t, nil, "")
		user := f.teammate(t, owner, "")
		group := f.buildGroup(t, owner, user)
		d := f.buildDraftDocument(t, owner, nil)
		f.membership(t, d, group, owner, "read")
		f.view(t, d, user)
		expectSameIDs(t, viewedIDs(t, f.as(t, user), nil), d.Id)
	})

	t.Run("should return viewed documents shared with a guest", func(t *testing.T) {
		owner := f.buildUser(t, nil, "")
		guest := f.teammate(t, owner, "guest")
		d := f.buildDocument(t, owner, nil)
		f.membership(t, d, guest, owner, "read")
		f.view(t, d, guest)
		expectSameIDs(t, viewedIDs(t, f.as(t, guest), nil), d.Id)
	})

	t.Run("should return viewed drafts with no collection", func(t *testing.T) {
		user := f.buildUser(t, nil, "")
		d := f.buildDraftDocument(t, user, map[string]any{"collectionId": nil})
		f.view(t, d, user)
		expectSameIDs(t, viewedIDs(t, f.as(t, user), nil), d.Id)
	})

	t.Run("should not return drafts with no collection created by another user", func(t *testing.T) {
		owner := f.buildUser(t, nil, "")
		user := f.teammate(t, owner, "")
		d := f.buildDraftDocument(t, owner, map[string]any{"collectionId": nil})
		f.view(t, d, user)
		expectLen(t, f.as(t, user).Post("/api/documents.viewed", nil), 0)
	})

	t.Run("should require authentication", func(t *testing.T) {
		f.as(t, nil).Post("/api/documents.viewed", nil).ExpectError(t, http.StatusUnauthorized, "Authentication required")
	})
}
