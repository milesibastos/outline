package documents_test

// These tests port server/routes/api/templates/templates.test.ts. Each
// subtest is named after the Node test it ports, except where one table
// covers several Node tests: those name the endpoint and the case.

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// buildCollection is the factory of the same name, through
// collections.create so that its creator is given an admin membership.
// Members can edit it unless permission is "" (private).
func (f *fixture) buildCollection(t *testing.T, creator *core.Record, permission, templateManagement string) *core.Record {
	t.Helper()
	body := map[string]any{"name": "Collection", "permission": nil}
	if permission != "" {
		body["permission"] = permission
	}
	if templateManagement != "" {
		body["templateManagement"] = templateManagement
	}
	data := f.as(t, creator).Post("/api/collections.create", body).Expect(t, http.StatusOK).Data()
	return f.find(t, "collections", data["id"].(string))
}

// buildTemplate is the factory of the same name: a published template by
// user in c, or in a new collection of theirs when c is nil.
func (f *fixture) buildTemplate(t *testing.T, user, c *core.Record, extra map[string]any) *core.Record {
	t.Helper()
	if c == nil {
		c = f.buildCollection(t, user, "read_write", "")
	}
	data := map[string]any{"template": true, "editorVersion": "12.0.0", "content": paragraphs("This is the text in an example template")}
	for k, v := range extra {
		data[k] = v
	}
	return f.doc(t, c, user, "Template", data)
}

// workspaceDraft is a draft workspace template by user.
func (f *fixture) workspaceDraft(t *testing.T, user *core.Record) *core.Record {
	t.Helper()
	return f.doc(t, nil, user, "Template", map[string]any{"template": true, "publishedAt": "", "content": templateData})
}

func expectIDs(t *testing.T, res testutil.Response, want ...string) {
	t.Helper()
	var got []string
	for _, item := range res.List() {
		got = append(got, item["id"].(string))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
}

// expectInvalidID checks zodIdType's message for a missing id.
func expectInvalidID(t *testing.T, res testutil.Response) {
	t.Helper()
	if res.Expect(t, http.StatusBadRequest).JSON["message"] != "id: Must be a valid UUID or slug" {
		t.Fatalf("unexpected message %v", res.JSON["message"])
	}
}

// jsonEqual compares values by their JSON, whatever the order of keys.
func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	normalize := func(v any) string {
		raw, err := json.Marshal(v)
		if err == nil {
			err = json.Unmarshal(raw, &v)
		}
		if err == nil {
			raw, err = json.Marshal(v)
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	return normalize(a) == normalize(b)
}

// should require authentication, for every templates endpoint.
func TestNodeTemplatesRequireAuthentication(t *testing.T) {
	f := setup(t)
	signedOut := f.as(t, nil)
	for _, path := range []string{"templates.list", "templates.info", "templates.update", "templates.duplicate", "templates.delete"} {
		t.Run(path, func(t *testing.T) {
			signedOut.Post("/api/"+path, nil).Expect(t, http.StatusUnauthorized)
		})
	}
}

// --- #templates.list ---------------------------------------------------------

// The list tests check the whole list, so each has its own workspace.
func TestNodeTemplatesList(t *testing.T) {
	t.Run("should list templates", func(t *testing.T) {
		f := setup(t)
		outsider := testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "someone@other.test", "admin")
		elsewhere := f.as(t, outsider).Post("/api/collections.create", map[string]any{"name": "Elsewhere"}).Expect(t, http.StatusOK).Data()
		f.buildTemplate(t, outsider, f.find(t, "collections", elsewhere["id"].(string)), map[string]any{"teamId": outsider.GetString("teamId")})
		template := f.buildTemplate(t, f.member, nil, nil)
		expectIDs(t, f.as(t, f.member).Post("/api/templates.list", nil).Expect(t, http.StatusOK), template.Id)
	})

	t.Run("should list the user's own drafts", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, nil, map[string]any{"publishedAt": ""})
		expectIDs(t, f.as(t, f.member).Post("/api/templates.list", nil).Expect(t, http.StatusOK), template.Id)
	})

	t.Run("should not list drafts created by another user", func(t *testing.T) {
		f := setup(t)
		f.workspaceDraft(t, f.other)
		expectIDs(t, f.as(t, f.member).Post("/api/templates.list", nil).Expect(t, http.StatusOK))
	})

	t.Run("should return an empty document for templates without content", func(t *testing.T) {
		f := setup(t)
		f.buildTemplate(t, f.member, nil, map[string]any{"content": nil})
		items := f.as(t, f.member).Post("/api/templates.list", nil).Expect(t, http.StatusOK).List()
		if len(items) != 1 {
			t.Fatalf("expected one template, got %v", items)
		}
		if data := items[0]["data"]; !jsonEqual(t, data, json.RawMessage(content.Empty)) {
			t.Fatalf("expected the empty document, got %v", data)
		}
	})

	t.Run("should list templates in collection", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.member, "read_write", "")
		template := f.buildTemplate(t, f.member, c, nil)
		f.buildTemplate(t, f.member, nil, nil)
		expectIDs(t, f.as(t, f.member).Post("/api/templates.list", map[string]any{"collectionId": c.Id}).Expect(t, http.StatusOK), template.Id)
	})

	t.Run("should not list templates in a private collection for an admin who is not a member", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.member, "", "")
		f.buildTemplate(t, f.member, c, nil)
		f.as(t, f.admin).Post("/api/templates.list", map[string]any{"collectionId": c.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should filter templates by query", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, nil, map[string]any{"title": "Meeting notes"})
		f.buildTemplate(t, f.member, nil, map[string]any{"title": "Project plan"})
		res := f.as(t, f.member).Post("/api/templates.list", map[string]any{"query": "meeting"}).Expect(t, http.StatusOK)
		expectIDs(t, res, template.Id)
		pagination, _ := res.JSON["pagination"].(map[string]any)
		if total := pagination["total"]; total != float64(1) {
			t.Fatalf("expected a total of 1, got %v", total)
		}
	})
}

// --- #templates.create -------------------------------------------------------

func TestNodeTemplatesCreate(t *testing.T) {
	f := setup(t)
	admin := f.as(t, f.admin)

	t.Run("should publish by default", func(t *testing.T) {
		data := admin.Post("/api/templates.create", map[string]any{"title": "My template", "data": paragraphs("hello")}).Expect(t, http.StatusOK).Data()
		if data["publishedAt"] == nil {
			t.Fatalf("expected a published template, got %v", data)
		}
	})

	t.Run("should not publish a template without content", func(t *testing.T) {
		admin.Post("/api/templates.create", map[string]any{"title": "My template", "data": content.Empty}).Expect(t, http.StatusBadRequest)
	})

	t.Run("should create an empty draft when publish is false", func(t *testing.T) {
		data := admin.Post("/api/templates.create", map[string]any{"title": "", "publish": false}).Expect(t, http.StatusOK).Data()
		if data["title"] != "" || data["publishedAt"] != nil {
			t.Fatalf("expected an empty draft, got %v", data)
		}
	})
}

// --- #templates.info ---------------------------------------------------------

func TestNodeTemplatesInfo(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)

	t.Run("should return template data", func(t *testing.T) {
		template := f.buildTemplate(t, f.member, f.open, nil)
		data := member.Post("/api/templates.info", map[string]any{"id": template.Id}).Expect(t, http.StatusOK).Data()
		if data["id"] != template.Id || data["title"] != template.GetString("title") {
			t.Fatalf("unexpected template %v", data)
		}
	})

	t.Run("should return a draft to the user that created it", func(t *testing.T) {
		template := f.buildTemplate(t, f.member, f.open, map[string]any{"publishedAt": ""})
		data := member.Post("/api/templates.info", map[string]any{"id": template.Id}).Expect(t, http.StatusOK).Data()
		if data["id"] != template.Id {
			t.Fatalf("unexpected template %v", data)
		}
	})

	t.Run("should not return a draft created by another user", func(t *testing.T) {
		member.Post("/api/templates.info", map[string]any{"id": f.workspaceDraft(t, f.other).Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should fail for invalid template id", func(t *testing.T) {
		member.Post("/api/templates.info", map[string]any{"id": "invalid"}).Expect(t, http.StatusBadRequest)
	})
}

// --- #templates.update -------------------------------------------------------

func TestNodeTemplatesUpdate(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)

	t.Run("should accept an empty document while drafting", func(t *testing.T) {
		template := f.buildTemplate(t, f.member, nil, map[string]any{"publishedAt": ""})
		data := member.Post("/api/templates.update", map[string]any{"id": template.Id, "title": "Still writing", "data": content.Empty}).Expect(t, http.StatusOK).Data()
		if data["title"] != "Still writing" {
			t.Fatalf("unexpected template %v", data)
		}
	})

	t.Run("should not publish a draft without content", func(t *testing.T) {
		template := f.buildTemplate(t, f.member, nil, map[string]any{"publishedAt": "", "content": content.Empty})
		member.Post("/api/templates.update", map[string]any{"id": template.Id, "publish": true}).Expect(t, http.StatusBadRequest)
	})

	t.Run("should publish a draft when publish is true", func(t *testing.T) {
		template := f.buildTemplate(t, f.member, nil, map[string]any{"publishedAt": ""})
		data := member.Post("/api/templates.update", map[string]any{"id": template.Id, "publish": true}).Expect(t, http.StatusOK).Data()
		if data["publishedAt"] == nil {
			t.Fatalf("expected a published template, got %v", data)
		}
	})

	t.Run("should update template title", func(t *testing.T) {
		template := f.buildTemplate(t, f.member, nil, map[string]any{"title": "Original title"})
		data := member.Post("/api/templates.update", map[string]any{"id": template.Id, "title": "New title"}).Expect(t, http.StatusOK).Data()
		if data["title"] != "New title" {
			t.Fatalf("unexpected template %v", data)
		}
	})

	t.Run("should update template content", func(t *testing.T) {
		template := f.buildTemplate(t, f.member, nil, map[string]any{"content": paragraphs("Original content")})
		data := member.Post("/api/templates.update", map[string]any{"id": template.Id, "data": paragraphs("hello")}).Expect(t, http.StatusOK).Data()
		if !jsonEqual(t, data["data"], paragraphs("hello")) {
			t.Fatalf("unexpected data %v", data["data"])
		}
	})

	t.Run("should fail with status 400 bad request when id is missing", func(t *testing.T) {
		expectInvalidID(t, member.Post("/api/templates.update", map[string]any{"title": "New title"}))
	})
}

// The tests that choose the collection are the same for templates.update
// ("move template") and templates.duplicate ("duplicate").
func TestNodeTemplatesCollectionChoice(t *testing.T) {
	f := setup(t)
	admin, member := f.as(t, f.admin), f.as(t, f.member)
	for _, path := range []string{"templates.update", "templates.duplicate"} {
		t.Run(path+": should allow admin to use another accessible collection", func(t *testing.T) {
			template := f.buildTemplate(t, f.admin, f.closed, nil)
			data := admin.Post("/api/"+path, map[string]any{"id": template.Id, "collectionId": f.open.Id}).Expect(t, http.StatusOK).Data()
			if data["collectionId"] != f.open.Id {
				t.Fatalf("unexpected template %v", data)
			}
		})

		t.Run(path+": should not allow a collection user has no access to", func(t *testing.T) {
			template := f.buildTemplate(t, f.member, nil, nil)
			member.Post("/api/"+path, map[string]any{"id": template.Id, "collectionId": f.closed.Id}).Expect(t, http.StatusForbidden)
		})

		t.Run(path+": should not allow non-admin to use workspace scope", func(t *testing.T) {
			// The member manages the collection's templates, so only the
			// workspace scope is refused.
			c := f.buildCollection(t, f.admin, "read_write", "read_write")
			template := f.buildTemplate(t, f.admin, c, nil)
			member.Post("/api/"+path, map[string]any{"id": template.Id}).Expect(t, http.StatusOK)
			member.Post("/api/"+path, map[string]any{"id": template.Id, "collectionId": nil}).Expect(t, http.StatusForbidden)
		})

		t.Run(path+": should allow admin to use workspace scope", func(t *testing.T) {
			template := f.buildTemplate(t, f.admin, f.open, nil)
			data := admin.Post("/api/"+path, map[string]any{"id": template.Id, "collectionId": nil}).Expect(t, http.StatusOK).Data()
			if data["collectionId"] != nil {
				t.Fatalf("expected a workspace template, got %v", data)
			}
		})
	}
}

// --- #templates.duplicate ----------------------------------------------------

func TestNodeTemplatesDuplicate(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)

	// expectCopy also covers "should set publishedAt on duplicated template".
	expectCopy := func(t *testing.T, data map[string]any, template *core.Record, title string) {
		t.Helper()
		if data["id"] == template.Id || data["title"] != title || data["publishedAt"] == nil ||
			!jsonEqual(t, data["data"], json.RawMessage(template.GetString("content"))) {
			t.Fatalf("unexpected copy %v", data)
		}
	}

	t.Run("should duplicate template", func(t *testing.T) {
		template := f.buildTemplate(t, f.member, nil, map[string]any{"title": "test"})
		expectCopy(t, member.Post("/api/templates.duplicate", map[string]any{"id": template.Id}).Expect(t, http.StatusOK).Data(), template, "test")
	})

	t.Run("should duplicate template with new title", func(t *testing.T) {
		template := f.buildTemplate(t, f.member, nil, nil)
		data := member.Post("/api/templates.duplicate", map[string]any{"id": template.Id, "title": "New title"}).Expect(t, http.StatusOK).Data()
		expectCopy(t, data, template, "New title")
	})

	t.Run("should fail for invalid template id", func(t *testing.T) {
		member.Post("/api/templates.duplicate", map[string]any{"id": "invalid"}).Expect(t, http.StatusBadRequest)
	})
}

// --- #templates.delete -------------------------------------------------------

func TestNodeTemplatesDelete(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)

	t.Run("should delete template", func(t *testing.T) {
		template := f.buildTemplate(t, f.member, nil, nil)
		if res := member.Post("/api/templates.delete", map[string]any{"id": template.Id}).Expect(t, http.StatusOK); res.JSON["success"] != true {
			t.Fatalf("unexpected response %v", res.JSON)
		}
	})

	t.Run("should fail with status 400 bad request when id is missing", func(t *testing.T) {
		expectInvalidID(t, member.Post("/api/templates.delete", nil))
	})
}

// --- templateManagement ------------------------------------------------------

func TestNodeTemplateManagement(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	create := func(t *testing.T, c *core.Record) testutil.Response {
		t.Helper()
		return member.Post("/api/templates.create", map[string]any{"collectionId": c.Id, "title": "Member template", "data": paragraphs("hello")})
	}

	t.Run("create: should allow member to create template when memberTemplateManagement is enabled", func(t *testing.T) {
		c := f.buildCollection(t, f.admin, "read_write", "read_write")
		data := create(t, c).Expect(t, http.StatusOK).Data()
		if data["title"] != "Member template" || data["collectionId"] != c.Id {
			t.Fatalf("unexpected template %v", data)
		}
	})

	t.Run("create: should not allow member to create template when memberTemplateManagement is disabled", func(t *testing.T) {
		create(t, f.buildCollection(t, f.admin, "read_write", "admin")).Expect(t, http.StatusForbidden)
	})

	for _, tc := range []struct {
		name, permission string
		status           int
	}{
		{"should allow member with explicit read_write membership to create template when enabled", "read_write", http.StatusOK},
		{"should not allow read-only member to create template even when enabled", "read", http.StatusForbidden},
	} {
		t.Run("create: "+tc.name, func(t *testing.T) {
			c := f.buildCollection(t, f.admin, "", "read_write")
			testutil.Save(t, f.app, "user_permissions", map[string]any{
				"outlineCollectionId": c.Id, "userId": f.member.Id, "permission": tc.permission, "createdById": f.admin.Id,
			})
			res := create(t, c).Expect(t, tc.status)
			if tc.status == http.StatusOK && res.Data()["title"] != "Member template" {
				t.Fatalf("unexpected template %v", res.Data())
			}
		})
	}

	for _, tc := range []struct {
		name, management string
		status           int
	}{
		{"enabled", "read_write", http.StatusOK},
		{"disabled", "admin", http.StatusForbidden},
	} {
		// managed is a template the admin made in a collection with the
		// templateManagement permission.
		managed := func(t *testing.T) (*core.Record, *core.Record) {
			t.Helper()
			c := f.buildCollection(t, f.admin, "read_write", tc.management)
			return c, f.buildTemplate(t, f.admin, c, nil)
		}

		t.Run("update: member when memberTemplateManagement is "+tc.name, func(t *testing.T) {
			_, template := managed(t)
			res := member.Post("/api/templates.update", map[string]any{"id": template.Id, "title": "Updated by member"}).Expect(t, tc.status)
			if tc.status == http.StatusOK && res.Data()["title"] != "Updated by member" {
				t.Fatalf("unexpected template %v", res.Data())
			}
		})

		t.Run("duplicate: member when memberTemplateManagement is "+tc.name, func(t *testing.T) {
			c, template := managed(t)
			res := member.Post("/api/templates.duplicate", map[string]any{"id": template.Id}).Expect(t, tc.status)
			if tc.status == http.StatusOK && res.Data()["collectionId"] != c.Id {
				t.Fatalf("unexpected copy %v", res.Data())
			}
		})

		t.Run("restore: member when memberTemplateManagement is "+tc.name, func(t *testing.T) {
			_, template := managed(t)
			if err := f.app.Save(withField(template, "deletedAt", types.NowDateTime())); err != nil {
				t.Fatal(err)
			}
			res := member.Post("/api/templates.restore", map[string]any{"id": template.Id}).Expect(t, tc.status)
			if tc.status == http.StatusOK && res.Data()["id"] != template.Id {
				t.Fatalf("unexpected template %v", res.Data())
			}
		})

		t.Run("delete: member when memberTemplateManagement is "+tc.name, func(t *testing.T) {
			_, template := managed(t)
			res := member.Post("/api/templates.delete", map[string]any{"id": template.Id}).Expect(t, tc.status)
			if tc.status == http.StatusOK && res.JSON["success"] != true {
				t.Fatalf("unexpected response %v", res.JSON)
			}
			if tc.status == http.StatusForbidden && f.count(t, "documents", dbx.HashExp{"id": template.Id, "deletedAt": ""}) != 1 {
				t.Fatal("expected the template to stay")
			}
		})
	}
}
