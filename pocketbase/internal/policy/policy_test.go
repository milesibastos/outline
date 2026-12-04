package policy_test

import (
	"reflect"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

type fixture struct {
	t                             *testing.T
	app                           core.App
	team                          *core.Record
	admin, member, viewer, guest  *core.Record
	open, private, personal, gone *core.Record
}

func newFixture(t *testing.T) *fixture {
	app := testutil.App(t)
	f := &fixture{t: t, app: app}
	f.team = testutil.Team(t, app, "Acme")
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.member = testutil.User(t, app, f.team, "member@acme.test", "member")
	f.viewer = testutil.User(t, app, f.team, "viewer@acme.test", "viewer")
	f.guest = testutil.User(t, app, f.team, "guest@acme.test", "guest")
	f.open = f.collection(map[string]any{"name": "Open", "permission": "read_write"})
	f.private = f.collection(map[string]any{"name": "Private"})
	f.personal = f.collection(map[string]any{"name": "Personal", "ownerId": f.member.Id})
	f.gone = f.collection(map[string]any{"name": "Gone", "permission": "read_write", "deletedAt": time.Now()})
	return f
}

func (f *fixture) collection(data map[string]any) *core.Record {
	data["teamId"] = f.team.Id
	data["createdById"] = f.admin.Id
	data["urlId"] = urls.NewURLID()
	return testutil.Save(f.t, f.app, "collections", data)
}

func (f *fixture) doc(c *core.Record, data map[string]any) *core.Record {
	data["teamId"] = f.team.Id
	data["urlId"] = urls.NewURLID()
	if c != nil {
		data["outlineCollectionId"] = c.Id
	}
	if data["createdById"] == nil {
		data["createdById"] = f.admin.Id
	}
	data["lastModifiedById"] = data["createdById"]
	return testutil.Save(f.t, f.app, "documents", data)
}

func (f *fixture) actor(u *core.Record) *policy.Actor { return policy.NewActor(u, f.team) }

func (f *fixture) coll(u, c *core.Record) *policy.Collection {
	loaded, err := policy.LoadCollection(f.app, f.actor(u), c)
	if err != nil {
		f.t.Fatal(err)
	}
	return loaded
}

func (f *fixture) document(u, d *core.Record) *policy.Document {
	loaded, err := policy.LoadDocument(f.app, f.actor(u), d)
	if err != nil {
		f.t.Fatal(err)
	}
	return loaded
}

func (f *fixture) canC(u *core.Record, action string, c *core.Record) policy.Ability {
	return policy.CollectionAbility(f.actor(u), action, f.coll(u, c))
}

func (f *fixture) canD(u *core.Record, action string, d *core.Record) policy.Ability {
	return policy.DocumentAbility(f.actor(u), action, f.document(u, d))
}

func expect(t *testing.T, name string, got, want policy.Ability) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %#v, want %#v", name, got, want)
	}
}

func TestCollectionRead(t *testing.T) {
	f := newFixture(t)
	expect(t, "member reads open", f.canC(f.member, "read", f.open), true)
	expect(t, "guest reads open", f.canC(f.guest, "read", f.open), false)
	expect(t, "member reads private", f.canC(f.member, "read", f.private), false)
	expect(t, "admin reads private", f.canC(f.admin, "read", f.private), true)
	expect(t, "owner reads personal", f.canC(f.member, "read", f.personal), true)
	expect(t, "admin reads personal", f.canC(f.admin, "read", f.personal), false)

	other := testutil.Team(t, f.app, "Other")
	alien := testutil.User(t, f.app, other, "alien@other.test", "admin")
	expect(t, "alien reads open", policy.CollectionAbility(policy.NewActor(alien, other), "read", f.coll(alien, f.open)), false)
}

func TestCollectionMembershipIDs(t *testing.T) {
	f := newFixture(t)
	m := testutil.Save(t, f.app, "user_permissions", map[string]any{
		"outlineCollectionId": f.private.Id, "userId": f.member.Id, "permission": "read", "createdById": f.admin.Id,
	})
	expect(t, "member reads private", f.canC(f.member, "read", f.private), []string{m.Id})
	expect(t, "read only cannot update docs", f.canC(f.member, "updateDocument", f.private), false)

	// A group membership grants access too, and both ids are listed.
	group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Eng", "teamId": f.team.Id, "createdById": f.admin.Id})
	testutil.Save(t, f.app, "group_users", map[string]any{"groupId": group.Id, "userId": f.member.Id, "createdById": f.admin.Id, "permission": "member"})
	gm := testutil.Save(t, f.app, "group_permissions", map[string]any{
		"outlineCollectionId": f.private.Id, "groupId": group.Id, "permission": "read_write", "createdById": f.admin.Id,
	})
	expect(t, "member reads private", f.canC(f.member, "read", f.private), []string{m.Id, gm.Id})
	expect(t, "group grants updateDocument", f.canC(f.member, "updateDocument", f.private), []string{gm.Id})

	// A deleted group grants nothing.
	group.Set("deletedAt", time.Now())
	if err := f.app.Save(group); err != nil {
		t.Fatal(err)
	}
	expect(t, "after group deleted", f.canC(f.member, "updateDocument", f.private), false)
}

func TestCollectionManagement(t *testing.T) {
	f := newFixture(t)
	expect(t, "admin updates", f.canC(f.admin, "update", f.open), true)
	expect(t, "member updates", f.canC(f.member, "update", f.open), false)
	expect(t, "admin moves", f.canC(f.admin, "move", f.open), true)
	expect(t, "personal cannot be archived", f.canC(f.member, "archive", f.personal), false)
	expect(t, "owner updates personal", f.canC(f.member, "update", f.personal), true)
	expect(t, "admin deletes", f.canC(f.admin, "delete", f.open), true)
	expect(t, "deleted is restorable", f.canC(f.admin, "restore", f.gone), true)
	expect(t, "member creates collections", policy.CanCreateCollection(f.actor(f.member)), true)
	expect(t, "viewer creates collections", policy.CanCreateCollection(f.actor(f.viewer)), false)
	expect(t, "viewer exports by default", f.canC(f.viewer, "download", f.open), true)

	// Personal documents turned off make the personal collection read-only.
	f.team.Set("preferences", map[string]any{"personalDocs": false})
	expect(t, "read-only personal", f.canC(f.member, "createDocument", f.personal), false)
}

func TestDocumentAbilities(t *testing.T) {
	f := newFixture(t)
	now := time.Now()
	published := f.doc(f.open, map[string]any{"title": "Pub", "publishedAt": now})
	draft := f.doc(f.open, map[string]any{"title": "Draft", "createdById": f.member.Id})
	privateDoc := f.doc(f.private, map[string]any{"title": "Secret", "publishedAt": now})

	expect(t, "member reads published", f.canD(f.member, "read", published), true)
	expect(t, "member updates published", f.canD(f.member, "update", published), true)
	expect(t, "viewer updates published", f.canD(f.viewer, "update", published), false)
	expect(t, "creator reads draft", f.canD(f.member, "read", draft), true)
	expect(t, "admin reads others' draft", f.canD(f.admin, "read", draft), false)
	expect(t, "member reads private doc", f.canD(f.member, "read", privateDoc), false)
	expect(t, "member unpublishes", f.canD(f.member, "unpublish", published), true)
	expect(t, "draft cannot be unpublished", f.canD(f.member, "unpublish", draft), false)
	expect(t, "member archives", f.canD(f.member, "archive", published), true)

	// A document membership grants access to the private document.
	m := testutil.Save(t, f.app, "user_permissions", map[string]any{
		"documentId": privateDoc.Id, "userId": f.member.Id, "permission": "read_write", "createdById": f.admin.Id,
	})
	expect(t, "membership read", f.canD(f.member, "read", privateDoc), []string{m.Id})
	expect(t, "membership update", f.canD(f.member, "update", privateDoc), []string{m.Id})

	// Comments follow the team setting unless the collection turns them off.
	expect(t, "member comments", f.canD(f.member, "comment", published), true)
	f.open.Set("commenting", false)
	if err := f.app.Save(f.open); err != nil {
		t.Fatal(err)
	}
	expect(t, "commenting off", f.canD(f.member, "comment", published), false)
	f.open.Set("commenting", true)
	if err := f.app.Save(f.open); err != nil {
		t.Fatal(err)
	}
	expect(t, "commenting on", f.canD(f.member, "comment", published), true)
	expect(t, "guest comments", f.canD(f.guest, "comment", published), false)

	// Deleted documents can be restored by members who could update them.
	published.Set("deletedAt", now)
	expect(t, "member restores", f.canD(f.member, "restore", published), true)
	expect(t, "admin deletes permanently", f.canD(f.admin, "permanentDelete", published), true)
	expect(t, "member deletes permanently", f.canD(f.member, "permanentDelete", published), false)
}

func TestNewCollectionsHaveNullCommenting(t *testing.T) {
	f := newFixture(t)
	if got := f.open.GetString("commenting"); got != "" && got != "null" {
		t.Fatalf("commenting = %q, want null", got)
	}
}

func TestPolicySerialization(t *testing.T) {
	f := newFixture(t)
	p := policy.CollectionPolicy(f.actor(f.member), f.coll(f.member, f.open))
	if p.ID != f.open.Id || len(p.Abilities) != len(policy.CollectionActions) {
		t.Fatalf("policy %#v", p)
	}
	if p.Abilities["read"] != true || p.Abilities["delete"] != false {
		t.Fatalf("abilities %#v", p.Abilities)
	}
}
