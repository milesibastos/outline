package documents_test

// These tests port server/routes/api/templates/templates.test.ts. Each
// test is named after the Node test it ports.

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// helloData is the content the Node tests create templates with.
var helloData = map[string]any{"type": "doc", "content": []any{
	map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "hello"}}},
}}

// buildCollection is the factory of the same name: a collection members can
// edit, unless data says otherwise, whose creator is given an admin
// membership as Collection's afterCreate hook does.
func (f *fixture) buildCollection(t *testing.T, creator *core.Record, data map[string]any) *core.Record {
	t.Helper()
	full := map[string]any{"name": "Collection", "permission": "read_write", "teamId": creator.GetString("teamId"), "createdById": creator.Id, "urlId": urls.NewURLID(), "index": "a"}
	for k, v := range data {
		full[k] = v
	}
	c := testutil.Save(t, f.app, "collections", full)
	f.membership(t, c, creator, "admin")
	return c
}

// membership gives user a membership of c with the permission.
func (f *fixture) membership(t *testing.T, c, user *core.Record, permission string) {
	t.Helper()
	testutil.Save(t, f.app, "user_permissions", map[string]any{
		"outlineCollectionId": c.Id, "userId": user.Id, "permission": permission, "createdById": c.GetString("createdById"),
	})
}

// buildTemplate is the factory of the same name: a published template by
// user in a new collection of theirs, unless data sets outlineCollectionId
// ("" for a workspace template).
func (f *fixture) buildTemplate(t *testing.T, user *core.Record, data map[string]any) *core.Record {
	t.Helper()
	full := map[string]any{
		"title": "Template", "urlId": urls.NewURLID(), "teamId": user.GetString("teamId"), "template": true,
		"createdById": user.Id, "lastModifiedById": user.Id, "editorVersion": "12.0.0",
		"publishedAt": types.NowDateTime(), "content": paragraphs("This is the text in an example template"),
	}
	for k, v := range data {
		full[k] = v
	}
	if _, ok := full["outlineCollectionId"]; !ok {
		full["outlineCollectionId"] = f.buildCollection(t, user, nil).Id
	}
	return testutil.Save(t, f.app, "documents", full)
}

// otherTeamUser is a member of a new workspace.
func (f *fixture) otherTeamUser(t *testing.T) *core.Record {
	return testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "someone@other.test", "member")
}

// expectUnauthenticated posts to path without a session.
func (f *fixture) expectUnauthenticated(t *testing.T, path string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	f.handler.ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("%s: expected 401, got %d: %s", path, res.Code, res.Body.String())
	}
}

// expectIDs fails unless the response lists the ids, in order.
func expectIDs(t *testing.T, res testutil.Response, want ...string) {
	t.Helper()
	var got []string
	for _, item := range res.List() {
		got = append(got, item["id"].(string))
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
}

// --- #templates.list ---------------------------------------------------------

func TestNodeTemplatesList(t *testing.T) {
	t.Run("should list templates", func(t *testing.T) {
		f := setup(t)
		f.buildTemplate(t, f.otherTeamUser(t), nil)
		template := f.buildTemplate(t, f.member, nil)
		expectIDs(t, f.as(t, f.member).Post("/api/templates.list", nil).Expect(t, http.StatusOK), template.Id)
	})

	t.Run("should list the user's own drafts", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, map[string]any{"publishedAt": ""})
		expectIDs(t, f.as(t, f.member).Post("/api/templates.list", nil).Expect(t, http.StatusOK), template.Id)
	})

	t.Run("should not list drafts created by another user", func(t *testing.T) {
		f := setup(t)
		f.buildTemplate(t, f.other, map[string]any{"outlineCollectionId": "", "publishedAt": ""})
		expectIDs(t, f.as(t, f.member).Post("/api/templates.list", nil).Expect(t, http.StatusOK))
	})

	t.Run("should return an empty document for templates without content", func(t *testing.T) {
		f := setup(t)
		f.buildTemplate(t, f.member, map[string]any{"content": nil})
		data := f.as(t, f.member).Post("/api/templates.list", nil).Expect(t, http.StatusOK).List()[0]["data"]
		want := map[string]any{"type": "doc", "content": []any{map[string]any{"content": []any{}, "type": "paragraph"}}}
		if !reflect.DeepEqual(data, want) {
			t.Fatalf("expected the empty document, got %v", data)
		}
	})

	t.Run("should list templates in collection", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.member, nil)
		template := f.buildTemplate(t, f.member, map[string]any{"outlineCollectionId": c.Id})
		f.buildTemplate(t, f.member, nil)
		expectIDs(t, f.as(t, f.member).Post("/api/templates.list", map[string]any{"collectionId": c.Id}).Expect(t, http.StatusOK), template.Id)
	})

	t.Run("should not list templates in a private collection for an admin who is not a member", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.member, map[string]any{"permission": ""})
		f.buildTemplate(t, f.member, map[string]any{"outlineCollectionId": c.Id})
		f.as(t, f.admin).Post("/api/templates.list", map[string]any{"collectionId": c.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should filter templates by query", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, map[string]any{"title": "Meeting notes"})
		f.buildTemplate(t, f.member, map[string]any{"title": "Project plan"})
		res := f.as(t, f.member).Post("/api/templates.list", map[string]any{"query": "meeting"}).Expect(t, http.StatusOK)
		expectIDs(t, res, template.Id)
		if total := res.JSON["pagination"].(map[string]any)["total"]; total != float64(1) {
			t.Fatalf("expected a total of 1, got %v", total)
		}
	})

	t.Run("should require authentication", func(t *testing.T) {
		setup(t).expectUnauthenticated(t, "/api/templates.list")
	})
}

// --- #templates.create -------------------------------------------------------

func TestNodeTemplatesCreate(t *testing.T) {
	t.Run("should publish by default", func(t *testing.T) {
		f := setup(t)
		data := f.as(t, f.admin).Post("/api/templates.create", map[string]any{"title": "My template", "data": helloData}).Expect(t, http.StatusOK).Data()
		if data["publishedAt"] == nil {
			t.Fatalf("expected a published template, got %v", data)
		}
	})

	t.Run("should not publish a template without content", func(t *testing.T) {
		f := setup(t)
		f.as(t, f.admin).Post("/api/templates.create", map[string]any{"title": "My template", "data": content.Empty}).Expect(t, http.StatusBadRequest)
	})

	t.Run("should create an empty draft when publish is false", func(t *testing.T) {
		f := setup(t)
		data := f.as(t, f.admin).Post("/api/templates.create", map[string]any{"title": "", "publish": false}).Expect(t, http.StatusOK).Data()
		if data["title"] != "" || data["publishedAt"] != nil {
			t.Fatalf("expected an empty draft, got %v", data)
		}
	})
}

// --- #templates.info ---------------------------------------------------------

func TestNodeTemplatesInfo(t *testing.T) {
	t.Run("should return template data", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, nil)
		data := f.as(t, f.member).Post("/api/templates.info", map[string]any{"id": template.Id}).Expect(t, http.StatusOK).Data()
		if data["id"] != template.Id || data["title"] != template.GetString("title") {
			t.Fatalf("unexpected template %v", data)
		}
	})

	t.Run("should return a draft to the user that created it", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, map[string]any{"publishedAt": ""})
		f.as(t, f.member).Post("/api/templates.info", map[string]any{"id": template.Id}).Expect(t, http.StatusOK)
	})

	t.Run("should not return a draft created by another user", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.other, map[string]any{"outlineCollectionId": "", "publishedAt": ""})
		f.as(t, f.member).Post("/api/templates.info", map[string]any{"id": template.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should require authentication", func(t *testing.T) {
		setup(t).expectUnauthenticated(t, "/api/templates.info")
	})

	t.Run("should fail for invalid template id", func(t *testing.T) {
		f := setup(t)
		f.as(t, f.member).Post("/api/templates.info", map[string]any{"id": "invalid"}).Expect(t, http.StatusBadRequest)
	})
}

// --- #templates.update -------------------------------------------------------

func TestNodeTemplatesUpdate(t *testing.T) {
	t.Run("should accept an empty document while drafting", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, map[string]any{"publishedAt": ""})
		data := f.as(t, f.member).Post("/api/templates.update", map[string]any{"id": template.Id, "title": "Still writing", "data": content.Empty}).Expect(t, http.StatusOK).Data()
		if data["title"] != "Still writing" {
			t.Fatalf("unexpected template %v", data)
		}
	})

	t.Run("should not publish a draft without content", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, map[string]any{"publishedAt": "", "content": content.Empty})
		f.as(t, f.member).Post("/api/templates.update", map[string]any{"id": template.Id, "publish": true}).Expect(t, http.StatusBadRequest)
	})

	t.Run("should publish a draft when publish is true", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, map[string]any{"publishedAt": ""})
		data := f.as(t, f.member).Post("/api/templates.update", map[string]any{"id": template.Id, "publish": true}).Expect(t, http.StatusOK).Data()
		if data["publishedAt"] == nil {
			t.Fatalf("expected a published template, got %v", data)
		}
	})

	t.Run("should update template title", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, map[string]any{"title": "Original title"})
		data := f.as(t, f.member).Post("/api/templates.update", map[string]any{"id": template.Id, "title": "New title"}).Expect(t, http.StatusOK).Data()
		if data["title"] != "New title" {
			t.Fatalf("unexpected template %v", data)
		}
	})

	t.Run("should update template content", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, map[string]any{"content": paragraphs("Original content")})
		data := f.as(t, f.member).Post("/api/templates.update", map[string]any{"id": template.Id, "data": helloData}).Expect(t, http.StatusOK).Data()
		if !reflect.DeepEqual(data["data"], helloData) {
			t.Fatalf("unexpected data %v", data["data"])
		}
	})

	t.Run("should allow admin to move template to another accessible collection", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.admin, nil)
		target := f.buildCollection(t, f.admin, nil)
		data := f.as(t, f.admin).Post("/api/templates.update", map[string]any{"id": template.Id, "collectionId": target.Id}).Expect(t, http.StatusOK).Data()
		if data["collectionId"] != target.Id {
			t.Fatalf("unexpected template %v", data)
		}
	})

	t.Run("should not allow moving template to a collection user has no access to", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, nil)
		inaccessible := f.buildCollection(t, f.admin, map[string]any{"permission": ""})
		f.as(t, f.member).Post("/api/templates.update", map[string]any{"id": template.Id, "collectionId": inaccessible.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should not allow non-admin to move template to workspace scope", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.admin, nil)
		f.as(t, f.member).Post("/api/templates.update", map[string]any{"id": template.Id, "collectionId": nil}).Expect(t, http.StatusForbidden)
	})

	t.Run("should allow admin to move template to workspace scope", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.admin, nil)
		data := f.as(t, f.admin).Post("/api/templates.update", map[string]any{"id": template.Id, "collectionId": nil}).Expect(t, http.StatusOK).Data()
		if data["collectionId"] != nil {
			t.Fatalf("expected a workspace template, got %v", data)
		}
	})

	t.Run("should fail with status 400 bad request when id is missing", func(t *testing.T) {
		f := setup(t)
		res := f.as(t, f.member).Post("/api/templates.update", map[string]any{"title": "New title"}).Expect(t, http.StatusBadRequest)
		if res.JSON["message"] != "id: Must be a valid UUID or slug" {
			t.Fatalf("unexpected message %v", res.JSON["message"])
		}
	})

	t.Run("should require authentication", func(t *testing.T) {
		setup(t).expectUnauthenticated(t, "/api/templates.update")
	})
}

// --- #templates.duplicate ----------------------------------------------------

func TestNodeTemplatesDuplicate(t *testing.T) {
	expectCopy := func(t *testing.T, data map[string]any, template *core.Record, title string) {
		t.Helper()
		var stored any
		if err := template.UnmarshalJSONField("content", &stored); err != nil {
			t.Fatal(err)
		}
		if data["id"] == template.Id || data["title"] != title || !reflect.DeepEqual(data["data"], stored) {
			t.Fatalf("unexpected copy %v", data)
		}
	}

	t.Run("should duplicate template", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, map[string]any{"title": "test"})
		data := f.as(t, f.member).Post("/api/templates.duplicate", map[string]any{"id": template.Id}).Expect(t, http.StatusOK).Data()
		expectCopy(t, data, template, "test")
	})

	t.Run("should duplicate template with new title", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, nil)
		data := f.as(t, f.member).Post("/api/templates.duplicate", map[string]any{"id": template.Id, "title": "New title"}).Expect(t, http.StatusOK).Data()
		expectCopy(t, data, template, "New title")
	})

	t.Run("should allow admin to duplicate to another accessible collection", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.admin, nil)
		target := f.buildCollection(t, f.admin, nil)
		data := f.as(t, f.admin).Post("/api/templates.duplicate", map[string]any{"id": template.Id, "collectionId": target.Id}).Expect(t, http.StatusOK).Data()
		if data["collectionId"] != target.Id {
			t.Fatalf("unexpected copy %v", data)
		}
	})

	t.Run("should not allow duplicating to a collection user has no access to", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, nil)
		inaccessible := f.buildCollection(t, f.admin, map[string]any{"permission": ""})
		f.as(t, f.member).Post("/api/templates.duplicate", map[string]any{"id": template.Id, "collectionId": inaccessible.Id}).Expect(t, http.StatusForbidden)
	})

	t.Run("should not allow non-admin to duplicate to workspace scope", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.admin, nil)
		f.as(t, f.member).Post("/api/templates.duplicate", map[string]any{"id": template.Id, "collectionId": nil}).Expect(t, http.StatusForbidden)
	})

	t.Run("should allow admin to duplicate to workspace scope", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.admin, nil)
		data := f.as(t, f.admin).Post("/api/templates.duplicate", map[string]any{"id": template.Id, "collectionId": nil}).Expect(t, http.StatusOK).Data()
		if data["collectionId"] != nil {
			t.Fatalf("expected a workspace template, got %v", data)
		}
	})

	t.Run("should set publishedAt on duplicated template", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, nil)
		data := f.as(t, f.member).Post("/api/templates.duplicate", map[string]any{"id": template.Id}).Expect(t, http.StatusOK).Data()
		if data["publishedAt"] == nil {
			t.Fatalf("expected a published copy, got %v", data)
		}
	})

	t.Run("should require authentication", func(t *testing.T) {
		setup(t).expectUnauthenticated(t, "/api/templates.duplicate")
	})

	t.Run("should fail for invalid template id", func(t *testing.T) {
		f := setup(t)
		f.as(t, f.member).Post("/api/templates.duplicate", map[string]any{"id": "invalid"}).Expect(t, http.StatusBadRequest)
	})
}

// --- #templates.delete -------------------------------------------------------

func TestNodeTemplatesDelete(t *testing.T) {
	t.Run("should delete template", func(t *testing.T) {
		f := setup(t)
		template := f.buildTemplate(t, f.member, nil)
		res := f.as(t, f.member).Post("/api/templates.delete", map[string]any{"id": template.Id}).Expect(t, http.StatusOK)
		if res.JSON["success"] != true {
			t.Fatalf("unexpected response %v", res.JSON)
		}
	})

	t.Run("should fail with status 400 bad request when id is missing", func(t *testing.T) {
		f := setup(t)
		res := f.as(t, f.member).Post("/api/templates.delete", nil).Expect(t, http.StatusBadRequest)
		if res.JSON["message"] != "id: Must be a valid UUID or slug" {
			t.Fatalf("unexpected message %v", res.JSON["message"])
		}
	})

	t.Run("should require authentication", func(t *testing.T) {
		setup(t).expectUnauthenticated(t, "/api/templates.delete")
	})
}

// --- templateManagement ------------------------------------------------------

// managedTemplate is the templateManagement tests' setup: a collection
// created by the admin with the templateManagement permission, and a
// template in it.
func (f *fixture) managedTemplate(t *testing.T, management string) (*core.Record, *core.Record) {
	t.Helper()
	c := f.buildCollection(t, f.admin, map[string]any{"templateManagement": management})
	return c, f.buildTemplate(t, f.admin, map[string]any{"outlineCollectionId": c.Id})
}

func TestNodeTemplateManagement(t *testing.T) {
	create := func(f *fixture, c *core.Record) testutil.Response {
		return f.as(t, f.member).Post("/api/templates.create", map[string]any{"collectionId": c.Id, "title": "Member template", "data": helloData})
	}

	t.Run("create: should allow member to create template when memberTemplateManagement is enabled", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.admin, map[string]any{"templateManagement": "read_write"})
		data := create(f, c).Expect(t, http.StatusOK).Data()
		if data["title"] != "Member template" || data["collectionId"] != c.Id {
			t.Fatalf("unexpected template %v", data)
		}
	})

	t.Run("create: should not allow member to create template when memberTemplateManagement is disabled", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.admin, map[string]any{"templateManagement": "admin"})
		create(f, c).Expect(t, http.StatusForbidden)
	})

	t.Run("create: should allow member with explicit read_write membership to create template when enabled", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.admin, map[string]any{"permission": "", "templateManagement": "read_write"})
		f.membership(t, c, f.member, "read_write")
		if data := create(f, c).Expect(t, http.StatusOK).Data(); data["title"] != "Member template" {
			t.Fatalf("unexpected template %v", data)
		}
	})

	t.Run("create: should not allow read-only member to create template even when enabled", func(t *testing.T) {
		f := setup(t)
		c := f.buildCollection(t, f.admin, map[string]any{"permission": "", "templateManagement": "read_write"})
		f.membership(t, c, f.member, "read")
		create(f, c).Expect(t, http.StatusForbidden)
	})

	for _, tc := range []struct {
		management string
		status     int
	}{{"read_write", http.StatusOK}, {"admin", http.StatusForbidden}} {
		enabled := map[bool]string{true: "enabled", false: "disabled"}[tc.status == http.StatusOK]

		t.Run("update: member and memberTemplateManagement "+enabled, func(t *testing.T) {
			f := setup(t)
			_, template := f.managedTemplate(t, tc.management)
			res := f.as(t, f.member).Post("/api/templates.update", map[string]any{"id": template.Id, "title": "Updated by member"}).Expect(t, tc.status)
			if tc.status == http.StatusOK && res.Data()["title"] != "Updated by member" {
				t.Fatalf("unexpected template %v", res.Data())
			}
		})

		t.Run("duplicate: member and memberTemplateManagement "+enabled, func(t *testing.T) {
			f := setup(t)
			c, template := f.managedTemplate(t, tc.management)
			res := f.as(t, f.member).Post("/api/templates.duplicate", map[string]any{"id": template.Id}).Expect(t, tc.status)
			if tc.status == http.StatusOK && res.Data()["collectionId"] != c.Id {
				t.Fatalf("unexpected copy %v", res.Data())
			}
		})

		t.Run("restore: member and memberTemplateManagement "+enabled, func(t *testing.T) {
			f := setup(t)
			_, template := f.managedTemplate(t, tc.management)
			if err := f.app.Save(withField(template, "deletedAt", types.NowDateTime())); err != nil {
				t.Fatal(err)
			}
			res := f.as(t, f.member).Post("/api/templates.restore", map[string]any{"id": template.Id}).Expect(t, tc.status)
			if tc.status == http.StatusOK && res.Data()["id"] != template.Id {
				t.Fatalf("unexpected template %v", res.Data())
			}
		})

		t.Run("delete: member and memberTemplateManagement "+enabled, func(t *testing.T) {
			f := setup(t)
			_, template := f.managedTemplate(t, tc.management)
			res := f.as(t, f.member).Post("/api/templates.delete", map[string]any{"id": template.Id}).Expect(t, tc.status)
			if tc.status == http.StatusOK && res.JSON["success"] != true {
				t.Fatalf("unexpected response %v", res.JSON)
			}
			if tc.status == http.StatusForbidden && f.count(t, "documents", dbx.HashExp{"id": template.Id, "deletedAt": ""}) != 1 {
				t.Fatal("expected the template to stay")
			}
		})
	}
}
