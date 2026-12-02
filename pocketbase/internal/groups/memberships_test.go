package groups_test

// Ports server/routes/api/groupMemberships/groupMemberships.test.ts.

import (
	"net/http"
	"testing"

	"github.com/pocketbase/pocketbase/core"
)

// shared sets up a private collection, a group with f.member in it, and
// returns a function that creates a published document there and shares it
// with the group.
func (f *fixture) shared(t *testing.T) (group *core.Record, share func(parentID string) string) {
	t.Helper()
	admin := f.as(t, f.admin)
	c := admin.Post("/api/collections.create", map[string]any{"name": "Private"}).Expect(t, http.StatusOK).Data()
	group = f.group(t, f.team, nil)
	f.addMember(t, group, f.member, "")
	return group, func(parentID string) string {
		t.Helper()
		body := map[string]any{"title": "Doc", "collectionId": c["id"], "publish": true}
		if parentID != "" {
			body["parentDocumentId"] = parentID
		}
		id := admin.Post("/api/documents.create", body).Expect(t, http.StatusOK).Data()["id"].(string)
		admin.Post("/api/documents.add_group", map[string]any{"id": id, "groupId": group.Id}).Expect(t, http.StatusOK)
		return id
	}
}

func TestGroupMembershipsList(t *testing.T) {
	t.Run("requires authentication", func(t *testing.T) {
		f := setup(t)
		f.anonymous(t, "/api/groupMemberships.list")
	})

	t.Run("returns the list of docs shared with group", func(t *testing.T) {
		f := setup(t)
		group, share := f.shared(t)
		id := share("")
		res := f.as(t, f.member).Post("/api/groupMemberships.list", nil).Expect(t, http.StatusOK)
		data := res.Data()
		docs, memberships := list(data["documents"]), list(data["groupMemberships"])
		if len(docs) != 1 || docs[0]["id"] != id || len(memberships) != 1 {
			t.Fatalf("unexpected data: %v", data)
		}
		if memberships[0]["documentId"] != id || memberships[0]["groupId"] != group.Id {
			t.Fatalf("unexpected membership: %v", memberships[0])
		}
		if groups := list(data["groups"]); len(groups) != 1 || groups[0]["id"] != group.Id {
			t.Fatalf("unexpected groups: %v", groups)
		}
		// Policies for the document, the membership and the group.
		if p := policies(res); len(p) != 3 || abilities(p[0])["read"] == false {
			t.Fatalf("unexpected policies: %v", p)
		}
	})

	t.Run("does not return documents nested under another shared document", func(t *testing.T) {
		f := setup(t)
		group, share := f.shared(t)
		admin := f.as(t, f.admin)
		c := admin.Post("/api/collections.list", nil).Expect(t, http.StatusOK).List()[0]
		parent := admin.Post("/api/documents.create", map[string]any{"title": "Parent", "collectionId": c["id"], "publish": true}).
			Expect(t, http.StatusOK).Data()["id"].(string)
		// The child is shared first, then its parent.
		share(parent)
		admin.Post("/api/documents.add_group", map[string]any{"id": parent, "groupId": group.Id}).Expect(t, http.StatusOK)

		res := f.as(t, f.member).Post("/api/groupMemberships.list", nil).Expect(t, http.StatusOK)
		memberships := list(res.Data()["groupMemberships"])
		if total := res.JSON["pagination"].(map[string]any)["total"]; total != float64(1) || len(memberships) != 1 || memberships[0]["documentId"] != parent {
			t.Fatalf("unexpected memberships: %v (total %v)", memberships, total)
		}
	})

	t.Run("returns total count in pagination", func(t *testing.T) {
		f := setup(t)
		_, share := f.shared(t)
		for range 3 {
			share("")
		}
		res := f.as(t, f.member).Post("/api/groupMemberships.list", map[string]any{"limit": 2}).Expect(t, http.StatusOK)
		if total := res.JSON["pagination"].(map[string]any)["total"]; total != float64(3) || len(list(res.Data()["groupMemberships"])) != 2 {
			t.Fatalf("unexpected page: %v", res.JSON["pagination"])
		}
	})

	t.Run("does not return memberships for deleted or archived documents", func(t *testing.T) {
		f := setup(t)
		_, share := f.shared(t)
		ids := []string{share(""), share(""), share("")}
		admin := f.as(t, f.admin)
		admin.Post("/api/documents.delete", map[string]any{"id": ids[0]}).Expect(t, http.StatusOK)
		admin.Post("/api/documents.archive", map[string]any{"id": ids[1]}).Expect(t, http.StatusOK)

		res := f.as(t, f.member).Post("/api/groupMemberships.list", nil).Expect(t, http.StatusOK)
		data := res.Data()
		memberships := list(data["groupMemberships"])
		if total := res.JSON["pagination"].(map[string]any)["total"]; total != float64(1) || len(memberships) != 1 ||
			memberships[0]["documentId"] != ids[2] || len(list(data["documents"])) != 1 {
			t.Fatalf("unexpected data: %v", data)
		}
	})

	t.Run("filters by group and leaves out deleted groups", func(t *testing.T) {
		f := setup(t)
		group, share := f.shared(t)
		share("")
		member := f.as(t, f.member)
		other := f.group(t, f.team, nil)
		if got := list(member.Post("/api/groupMemberships.list", map[string]any{"groupId": other.Id}).Expect(t, http.StatusOK).Data()["groupMemberships"]); len(got) != 0 {
			t.Fatalf("unexpected memberships for another group: %v", got)
		}
		f.as(t, f.admin).Post("/api/groups.delete", map[string]any{"id": group.Id}).Expect(t, http.StatusOK)
		if got := list(member.Post("/api/groupMemberships.list", nil).Expect(t, http.StatusOK).Data()["groupMemberships"]); len(got) != 0 {
			t.Fatalf("unexpected memberships of a deleted group: %v", got)
		}
	})
}
