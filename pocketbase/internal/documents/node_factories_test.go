package documents_test

// The helpers below port the factories of server/test/factories.ts that the
// Node tests of documents.test.ts use. Each Node factory builds its own
// workspace unless given one, so the ported tests share the fixture's app
// but build their users in new teams, as the Node tests do.

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

var nodeUsers = 0

// buildTeam is the factory of the same name.
func (f *fixture) buildTeam(t *testing.T) *core.Record {
	t.Helper()
	return testutil.Team(t, f.app, "Team")
}

// buildUser is the factory of the same name, with a role ("" is a
// member): a user of team, or of a new team when team is nil.
func (f *fixture) buildUser(t *testing.T, team *core.Record, role string) *core.Record {
	t.Helper()
	return f.named(t, team, "", role)
}

// named is buildUser with a name ("" for a generated one).
func (f *fixture) named(t *testing.T, team *core.Record, name, role string) *core.Record {
	t.Helper()
	if team == nil {
		team = f.buildTeam(t)
	}
	if role == "" {
		role = "member"
	}
	nodeUsers++
	if name == "" {
		name = fmt.Sprintf("User %d", nodeUsers)
	}
	return testutil.Save(t, f.app, "users", map[string]any{
		"name": name, "email": fmt.Sprintf("user%d@example.test", nodeUsers), "teamId": team.Id, "role": role,
	})
}

// teammate is buildUser in user's workspace.
func (f *fixture) teammate(t *testing.T, user *core.Record, role string) *core.Record {
	t.Helper()
	return f.buildUser(t, f.teamOf(t, user), role)
}

// teamOf returns the user's workspace.
func (f *fixture) teamOf(t *testing.T, user *core.Record) *core.Record {
	t.Helper()
	return f.find(t, "teams", user.GetString("teamId"))
}

// buildDocument is the factory of the same name: a published document by
// user with extra's text, or Node's example text when extra has none, as
// its content. Without a collectionId in extra, it is in a new collection
// of user's, as in Node; a nil or empty collectionId makes a draft without
// a collection.
func (f *fixture) buildDocument(t *testing.T, user *core.Record, extra map[string]any) *core.Record {
	t.Helper()

	// Node keeps an empty text (overrides.text ?? example), whose content
	// is an empty document.
	text, ok := extra["text"].(string)
	if !ok {
		text = "This is the text in an example document"
	}
	var body any = content.EmptyDoc
	if text != "" {
		body = paragraphs(text)
	}
	data := map[string]any{"editorVersion": "12.0.0", "text": text, "content": body}
	collectionID, set := extra["collectionId"]
	if !set {
		collectionID = f.buildCollection(t, user, "read_write", "").Id
	}
	if id, _ := collectionID.(string); id != "" {
		data["outlineCollectionId"] = id
	} else {
		data["publishedAt"] = ""
	}
	maps.Copy(data, extra)
	delete(data, "collectionId")
	urlIDs++
	if _, ok := data["title"]; !ok {
		data["title"] = fmt.Sprintf("Document %d", urlIDs)
	}
	return testutil.Document(t, f.app, nil, user, data["title"].(string), data)
}

// buildDraftDocument is the factory of the same name.
func (f *fixture) buildDraftDocument(t *testing.T, user *core.Record, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{"publishedAt": ""}
	maps.Copy(data, extra)
	return f.buildDocument(t, user, data)
}

// buildGroup is the factory of the same name, with members added as
// group.$add("user", ...) does.
func (f *fixture) buildGroup(t *testing.T, creator *core.Record, members ...*core.Record) *core.Record {
	t.Helper()
	g := testutil.Save(t, f.app, "groups", map[string]any{"name": "Group", "teamId": creator.GetString("teamId"), "createdById": creator.Id})
	for _, u := range members {
		testutil.Save(t, f.app, "group_users", map[string]any{"groupId": g.Id, "userId": u.Id, "createdById": creator.Id})
	}
	return g
}

// membership is UserMembership.create (GroupMembership.create when member
// is a group) on target, a document or a collection.
func (f *fixture) membership(t *testing.T, target, member, creator *core.Record, permission string) *core.Record {
	t.Helper()
	table, key := "user_permissions", "userId"
	if member.Collection().Name == "groups" {
		table, key = "group_permissions", "groupId"
	}
	scope := "documentId"
	if target.Collection().Name == "collections" {
		scope = "outlineCollectionId"
	}
	return testutil.Save(t, f.app, table, map[string]any{key: member.Id, scope: target.Id, "createdById": creator.Id, "permission": permission})
}

// view is View.incrementOrCreate.
func (f *fixture) view(t *testing.T, d, user *core.Record) *core.Record {
	t.Helper()
	return testutil.Save(t, f.app, "views", map[string]any{"documentId": d.Id, "userId": user.Id, "count": 1})
}

// destroy is Document.destroyWithCtx as user.
func (f *fixture) destroy(t *testing.T, d, user *core.Record) {
	t.Helper()
	r := service.NewTaskRequest(context.Background(), f.app, service.Deps{Content: f.stub}, user, f.teamOf(t, user), "127.0.0.1")
	if err := documents.Destroy(r, f.app, f.find(t, "documents", d.Id)); err != nil {
		t.Fatal(err)
	}
}

// archive is Document.archiveWithCtx as user, through documents.archive.
func (f *fixture) archive(t *testing.T, d, user *core.Record) {
	t.Helper()
	f.as(t, user).Post("/api/documents.archive", map[string]any{"id": d.Id}).Expect(t, 200)
}

// setColumns updates the record's columns in the database, without hooks
// or timestamps, as Model.update with hooks: false and silent: true.
func (f *fixture) setColumns(t *testing.T, rec *core.Record, values map[string]any) {
	t.Helper()
	if _, err := f.app.DB().Update(rec.Collection().Name, values, dbx.HashExp{"id": rec.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
}

// ago is now less d, as a stored date.
func ago(days int) types.DateTime {
	return types.NowDateTime().AddDate(0, 0, -days)
}
