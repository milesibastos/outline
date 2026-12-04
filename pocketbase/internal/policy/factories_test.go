package policy_test

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// builder makes records the way server/test/factories.ts does, so the
// ported Node policy tests can set up the same cases. Each case builds its
// own workspace in an app shared by the test.
type builder struct {
	t   *testing.T
	app core.App
}

func build(t *testing.T, app core.App) *builder { return &builder{t: t, app: app} }

// team is buildTeam with the preferences. Like Team.setPreferences, it lets
// members invite unless prefs says otherwise.
func (b *builder) team(prefs map[string]any) *core.Record {
	merged := map[string]any{"membersCanInvite": true}
	maps.Copy(merged, prefs)
	return testutil.Save(b.t, b.app, "teams", map[string]any{"name": "Team", "preferences": merged})
}

// setPreference is team.setPreference followed by team.save.
func (b *builder) setPreference(team *core.Record, key string, value any) {
	b.t.Helper()
	prefs := map[string]any{}
	_ = team.UnmarshalJSONField("preferences", &prefs)
	prefs[key] = value
	team.Set("preferences", prefs)
	if err := b.app.Save(team); err != nil {
		b.t.Fatal(err)
	}
}

// user is buildUser with a role.
func (b *builder) user(team *core.Record, role string) *core.Record {
	email := fmt.Sprintf("user%s@example.test", urls.NewURLID())
	return testutil.User(b.t, b.app, team, email, role)
}

// collection is buildCollection: open to the team for reading and writing
// unless data sets a permission, created by a new member unless creator is
// given. Like Collection.onAfterCreate, the creator manages it.
func (b *builder) collection(team, creator *core.Record, data map[string]any) *core.Record {
	if creator == nil {
		creator = b.user(team, policy.RoleMember)
	}
	fields := map[string]any{"name": "Collection", "permission": policy.PermissionReadWrite}
	maps.Copy(fields, data)
	fields["teamId"] = team.Id
	fields["createdById"] = creator.Id
	fields["urlId"] = urls.NewURLID()
	c := testutil.Save(b.t, b.app, "collections", fields)
	if err := collections.EnsureManager(context.Background(), b.app, c.Id, creator.Id); err != nil {
		b.t.Fatal(err)
	}
	return c
}

// personalCollection is buildPersonalCollection.
func (b *builder) personalCollection(owner *core.Record) *core.Record {
	team, err := b.app.FindRecordById("teams", owner.GetString("teamId"))
	if err != nil {
		b.t.Fatal(err)
	}
	return b.collection(team, owner, map[string]any{"name": "Personal", "ownerId": owner.Id, "permission": ""})
}

// document is buildDocument: published, created by a new member unless
// creator is given, in a new collection of the creator unless c is given.
func (b *builder) document(team, creator, c *core.Record, data map[string]any) *core.Record {
	if creator == nil {
		creator = b.user(team, policy.RoleMember)
	}
	if c == nil {
		c = b.collection(team, creator, nil)
	}
	return testutil.Document(b.t, b.app, c, creator, "Document", data)
}

// draft is buildDraftDocument.
func (b *builder) draft(team, creator, c *core.Record) *core.Record {
	return b.document(team, creator, c, map[string]any{"publishedAt": ""})
}

// membership is UserMembership.create for the record that column points
// at (outlineCollectionId or documentId), created by the user.
func (b *builder) membership(column string, target, user *core.Record, permission string) *core.Record {
	return b.grant(column, target, user, user, permission)
}

// grant is membership created by another user.
func (b *builder) grant(column string, target, user, by *core.Record, permission string) *core.Record {
	return testutil.Save(b.t, b.app, "user_permissions", map[string]any{
		column: target.Id, "userId": user.Id, "permission": permission, "createdById": by.Id,
	})
}

// destroy soft-deletes a document or collection.
func (b *builder) destroy(rec *core.Record) {
	testutil.Set(b.t, b.app, rec, "deletedAt", "2024-01-01 00:00:00.000Z")
}

// actor is the user with their workspace as it is now in the database.
func (b *builder) actor(user *core.Record) *policy.Actor {
	team, err := b.app.FindRecordById("teams", user.GetString("teamId"))
	if err != nil {
		b.t.Fatal(err)
	}
	return policy.NewActor(user, team)
}

// collectionAbilities is serialize(user, collection) after
// Collection.findByPk(id, { userId }).
func (b *builder) collectionAbilities(user, c *core.Record) map[string]policy.Ability {
	a := b.actor(user)
	loaded, err := policy.LoadCollection(b.app, a, c)
	if err != nil {
		b.t.Fatal(err)
	}
	return policy.CollectionPolicy(a, loaded).Abilities
}

// documentAbilities is serialize(user, document) after
// Document.findByPk(id, { userId }).
func (b *builder) documentAbilities(user, d *core.Record) map[string]policy.Ability {
	a := b.actor(user)
	loaded, err := policy.LoadDocument(b.app, a, d)
	if err != nil {
		b.t.Fatal(err)
	}
	return policy.DocumentPolicy(a, loaded).Abilities
}

// want maps abilities to their expected outcome: true for a truthy ability
// (toBeTruthy), false for exactly false (toEqual(false)).
type want map[string]bool

func check(t *testing.T, abilities map[string]policy.Ability, w want) {
	t.Helper()
	for action, allowed := range w {
		got, ok := abilities[action]
		switch {
		case !ok:
			t.Errorf("%s: no such ability", action)
		case allowed && !policy.Allowed(got):
			t.Errorf("%s: got %#v, want truthy", action, got)
		case !allowed && got != false:
			t.Errorf("%s: got %#v, want false", action, got)
		}
	}
}

// checkNothing expects every ability to be false.
func checkNothing(t *testing.T, abilities map[string]policy.Ability) {
	t.Helper()
	for action, got := range abilities {
		if got != false {
			t.Errorf("%s: got %#v, want false", action, got)
		}
	}
}

// split expects the allowed actions to be truthy and the denied ones false.
func split(allowed, denied []string) want {
	w := all(true, allowed...)
	maps.Copy(w, all(false, denied...))
	return w
}

// all expects the same outcome for each of the actions.
func all(allowed bool, actions ...string) want {
	w := want{}
	for _, a := range actions {
		w[a] = allowed
	}
	return w
}

// unsaved returns a record of the collection with Outline's defaults and
// the fields, for policies that only read its columns.
func unsaved(t *testing.T, app core.App, collection string, data map[string]any) *core.Record {
	t.Helper()
	r, err := records.NewIn(app, collection)
	if err != nil {
		t.Fatal(err)
	}
	r.Load(data)
	return r
}
