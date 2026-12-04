package groupsync_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/groups"
	"github.com/milesibastos/outline/pocketbase/internal/groupsync"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/vault"
)

// These tests port server/commands/groupsSyncer.test.ts and
// server/queues/tasks/SyncUserGroupsTask.test.ts.

type fixture struct {
	app            core.App
	events         *testutil.Events
	team, user     *core.Record
	provider       *core.Record
	authentication *core.Record
}

func setup(t *testing.T, role string) *fixture {
	t.Helper()
	app := testutil.App(t)
	stub := &content.Stub{}
	deps := service.Deps{Content: stub, Collab: stub, Jobs: &testutil.Jobs{}, Events: &testutil.Events{}}.WithDefaults(app)
	events.Register(app, deps.Events, groups.Audited...)
	groups.Register(app, deps)

	f := &fixture{app: app, events: deps.Events.(*testutil.Events)}
	f.team = testutil.Team(t, app, "Acme")
	f.user = testutil.User(t, app, f.team, "ada@acme.test", role)
	f.provider = testutil.Save(t, app, "authentication_providers", map[string]any{
		"name": "oidc", "providerId": "sso.acme.test", "teamId": f.team.Id, "enabled": true,
		"settings": map[string]any{"groupSyncEnabled": true},
	})
	f.authentication = testutil.Save(t, app, "user_authentications", map[string]any{
		"userId": f.user.Id, "authenticationProviderId": f.provider.Id, "providerId": "ada",
		"accessToken": "access-token", "lastValidatedAt": types.NowDateTime(),
	})
	return f
}

// sync runs Sync in a transaction, as the task does.
func (f *fixture) sync(t *testing.T, groups ...groupsync.ExternalGroup) groupsync.Result {
	t.Helper()
	var result groupsync.Result
	err := f.app.RunInTransaction(func(tx core.App) error {
		var err error
		result, err = groupsync.Sync(context.Background(), tx, f.user, f.team, f.provider, groups)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func (f *fixture) group(t *testing.T, name string) *core.Record {
	t.Helper()
	g, err := f.app.FindFirstRecordByFilter("groups", "teamId = {:team} && name = {:name}",
		dbx.Params{"team": f.team.Id, "name": name})
	if err != nil {
		t.Fatalf("group %q: %v", name, err)
	}
	return g
}

func (f *fixture) reload(t *testing.T, r *core.Record) *core.Record {
	t.Helper()
	fresh, err := f.app.FindRecordById(r.Collection().Name, r.Id)
	if err != nil {
		t.Fatal(err)
	}
	return fresh
}

func ptr(s string) *string { return &s }

func TestSyncCreatesGroupsAndMemberships(t *testing.T) {
	f := setup(t, policy.RoleMember)
	result := f.sync(t, groupsync.ExternalGroup{ID: "ext-1", Name: "Engineering"}, groupsync.ExternalGroup{ID: "ext-2", Name: "Design"})
	if result != (groupsync.Result{GroupsCreated: 2, MembershipsAdded: 2}) {
		t.Fatalf("unexpected result %+v", result)
	}
	var names []string
	if err := f.app.DB().Select("name").From("groups").Where(dbx.HashExp{"teamId": f.team.Id}).OrderBy("name").Column(&names); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names, []string{"Design", "Engineering"}) {
		t.Fatalf("unexpected groups %v", names)
	}
	if len(f.events.Named("groups.create")) != 2 || len(f.events.Named("groups.add_user")) != 2 {
		t.Fatalf("unexpected events %+v", f.events.All())
	}
}

func TestSyncDoesNotAddGuests(t *testing.T) {
	f := setup(t, policy.RoleGuest)
	result := f.sync(t, groupsync.ExternalGroup{ID: "ext-1", Name: "Engineering"})
	if result.MembershipsAdded != 0 {
		t.Fatalf("unexpected result %+v", result)
	}
	if n := testutil.Count(t, f.app, "group_users", dbx.HashExp{"userId": f.user.Id}); n != 0 {
		t.Fatalf("expected no memberships, got %d", n)
	}
}

func TestSyncUpdatesGroupName(t *testing.T) {
	f := setup(t, policy.RoleMember)
	f.sync(t, groupsync.ExternalGroup{ID: "ext-1", Name: "Engineering"})
	before := f.group(t, "Engineering")

	f.sync(t, groupsync.ExternalGroup{ID: "ext-1", Name: "Platform Engineering"})
	if got := f.reload(t, before).GetString("name"); got != "Platform Engineering" {
		t.Fatalf("group name %q", got)
	}
	external, err := f.app.FindFirstRecordByData("external_groups", "externalId", "ext-1")
	if err != nil {
		t.Fatal(err)
	}
	if external.GetString("name") != "Platform Engineering" {
		t.Fatalf("external group name %q", external.GetString("name"))
	}
}

func TestSyncUpdatesGroupDescription(t *testing.T) {
	f := setup(t, policy.RoleMember)
	f.sync(t, groupsync.ExternalGroup{ID: "ext-1", Name: "Engineering", Description: ptr("  All engineers  ")})
	group := f.group(t, "Engineering")
	if got := group.GetString("description"); got != "All engineers" {
		t.Fatalf("description %q", got)
	}

	f.sync(t, groupsync.ExternalGroup{ID: "ext-1", Name: "Engineering", Description: ptr("Platform team")})
	if got := f.reload(t, group).GetString("description"); got != "Platform team" {
		t.Fatalf("description %q", got)
	}

	// A provider that reports no description leaves it as it is.
	f.sync(t, groupsync.ExternalGroup{ID: "ext-1", Name: "Engineering"})
	if got := f.reload(t, group).GetString("description"); got != "Platform team" {
		t.Fatalf("description %q", got)
	}

	// An empty one clears it.
	f.sync(t, groupsync.ExternalGroup{ID: "ext-1", Name: "Engineering", Description: ptr("")})
	if got := f.reload(t, group).GetString("description"); got != "" {
		t.Fatalf("description %q", got)
	}
}

func TestSyncGroupsWithDuplicateNames(t *testing.T) {
	f := setup(t, policy.RoleMember)
	testutil.Save(t, f.app, "groups", map[string]any{"teamId": f.team.Id, "name": "All Company", "createdById": f.user.Id})
	reported := []groupsync.ExternalGroup{
		{ID: "ext-1", Name: "All Company", Description: ptr("Everyone")},
		{ID: "ext-2", Name: "All Company", Description: ptr("Also everyone")},
	}
	f.sync(t, reported...)

	// A second sync updates the existing groups in place.
	if result := f.sync(t, reported...); result.GroupsCreated != 0 {
		t.Fatalf("unexpected result %+v", result)
	}
	type row struct {
		Name        string `db:"name"`
		ExternalID  string `db:"externalId"`
		Description string `db:"description"`
	}
	var got []row
	err := f.app.DB().Select("name", "externalId", "description").From("groups").
		Where(dbx.HashExp{"teamId": f.team.Id}).OrderBy("externalId").All(&got)
	if err != nil {
		t.Fatal(err)
	}
	want := []row{
		{"All Company", "", ""},
		{"All Company", "ext-1", "Everyone"},
		{"All Company", "ext-2", "Also everyone"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("unexpected groups %+v", got)
	}
}

func TestSyncBackfillsExternalID(t *testing.T) {
	f := setup(t, policy.RoleMember)
	group := testutil.Save(t, f.app, "groups", map[string]any{"teamId": f.team.Id, "name": "Design", "createdById": f.user.Id})
	testutil.Save(t, f.app, "external_groups", map[string]any{
		"externalId": "ext-1", "name": "Design", "groupId": group.Id,
		"authenticationProviderId": f.provider.Id, "teamId": f.team.Id,
	})
	f.sync(t, groupsync.ExternalGroup{ID: "ext-1", Name: "Design"})
	if got := f.reload(t, group).GetString("externalId"); got != "ext-1" {
		t.Fatalf("externalId %q", got)
	}
}

func TestSyncRemovesStaleMemberships(t *testing.T) {
	f := setup(t, policy.RoleMember)
	f.sync(t, groupsync.ExternalGroup{ID: "ext-1", Name: "Engineering"}, groupsync.ExternalGroup{ID: "ext-2", Name: "Design"})

	result := f.sync(t, groupsync.ExternalGroup{ID: "ext-1", Name: "Engineering"})
	if result.MembershipsRemoved != 1 {
		t.Fatalf("unexpected result %+v", result)
	}
	design := f.group(t, "Design")
	if n := testutil.Count(t, f.app, "group_users", dbx.HashExp{"groupId": design.Id, "userId": f.user.Id}); n != 0 {
		t.Fatalf("expected the Design membership to be removed")
	}
	var names []string
	for _, ev := range f.events.All() {
		if ev.ModelID == design.Id && ev.Name != "groups.create" {
			names = append(names, ev.Name)
		}
	}
	if !slices.Equal(names, []string{"groups.add_user", "groups.remove_user"}) {
		t.Fatalf("unexpected events %v", names)
	}
}

func TestSyncDoesNotDuplicateMemberships(t *testing.T) {
	f := setup(t, policy.RoleMember)
	f.sync(t, groupsync.ExternalGroup{ID: "ext-1", Name: "Engineering"})
	result := f.sync(t, groupsync.ExternalGroup{ID: "ext-1", Name: "Engineering"})
	if result.GroupsCreated != 0 || result.MembershipsAdded != 0 {
		t.Fatalf("unexpected result %+v", result)
	}
	if n := testutil.Count(t, f.app, "group_users", dbx.HashExp{"userId": f.user.Id}); n != 1 {
		t.Fatalf("expected one membership, got %d", n)
	}
}

func TestSyncRemovesAllMembershipsWhenNoGroups(t *testing.T) {
	f := setup(t, policy.RoleMember)
	f.sync(t, groupsync.ExternalGroup{ID: "ext-1", Name: "Engineering"})
	if result := f.sync(t); result.MembershipsRemoved != 1 {
		t.Fatalf("unexpected result %+v", result)
	}
}

func TestSyncLeavesOtherMembershipsAlone(t *testing.T) {
	f := setup(t, policy.RoleMember)
	f.sync(t, groupsync.ExternalGroup{ID: "ext-1", Name: "Engineering"})

	// A group the user joined by hand, and a synced group of another user.
	manual := testutil.Save(t, f.app, "groups", map[string]any{"teamId": f.team.Id, "name": "Book club", "createdById": f.user.Id})
	testutil.Save(t, f.app, "group_users", map[string]any{"groupId": manual.Id, "userId": f.user.Id, "createdById": f.user.Id, "permission": "member"})

	if result := f.sync(t); result.MembershipsRemoved != 1 {
		t.Fatalf("unexpected result %+v", result)
	}
	if n := testutil.Count(t, f.app, "group_users", dbx.HashExp{"groupId": manual.Id}); n != 1 {
		t.Fatalf("expected the manual membership to stay")
	}
}

// --- SyncUserGroupsTask ------------------------------------------------------

// fakeProvider is a group sync provider that returns groups, or err.
type fakeProvider struct {
	groups []groupsync.ExternalGroup
	err    error

	calls    int
	token    string
	settings map[string]any
}

func (p *fakeProvider) FetchUserGroups(_ context.Context, token string, settings map[string]any) ([]groupsync.ExternalGroup, error) {
	p.calls++
	p.token, p.settings = token, settings
	return p.groups, p.err
}

// entitle puts the workspace on a plan with group sync, as the Node tests
// mock Team.plan to Business.
func entitle(t *testing.T) {
	t.Helper()
	previous := policy.Entitlements
	policy.Entitlements = append(slices.Clone(previous), policy.FeatureGroupSync)
	t.Cleanup(func() { policy.Entitlements = previous })
}

func (f *fixture) perform(t *testing.T, p *fakeProvider) error {
	t.Helper()
	return groupsync.SyncUserGroups(context.Background(), f.app, "", map[string]groupsync.Provider{"oidc": p}, f.authentication.Id)
}

func TestTaskJobKeyIsUniqueToTheAuthentication(t *testing.T) {
	if got := (groupsync.Props{UserAuthenticationID: "abc"}).JobKey(); got != "sync-user-groups:abc" {
		t.Fatalf("job key %q", got)
	}
}

func TestTaskSyncsGroupsWithTheStoredAccessToken(t *testing.T) {
	entitle(t)
	f := setup(t, policy.RoleMember)
	provider := &fakeProvider{groups: []groupsync.ExternalGroup{{ID: "ext-1", Name: "Engineering"}}}

	// Through the queue, as scheduled.
	q := jobs.New(f.app, jobs.Config{PollInterval: 10 * time.Millisecond})
	groupsync.RegisterTasks(q, "", map[string]groupsync.Provider{"oidc": provider})
	if err := q.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.Stop)
	if err := q.EnqueueWith(f.app, groupsync.Task, groupsync.Props{UserAuthenticationID: f.authentication.Id}, jobs.Options{}); err != nil {
		t.Fatal(err)
	}
	testutil.WaitForJobs(t, f.app)

	if provider.token != "access-token" || provider.settings["groupSyncEnabled"] != true {
		t.Fatalf("provider called with %q %v", provider.token, provider.settings)
	}
	group := f.group(t, "Engineering")
	if n := testutil.Count(t, f.app, "group_users", dbx.HashExp{"groupId": group.Id, "userId": f.user.Id}); n != 1 {
		t.Fatalf("expected a membership")
	}
}

func TestTaskDecryptsTheAccessToken(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	entitle(t)
	f := setup(t, policy.RoleMember)
	testutil.Set(t, f.app, f.authentication, "accessToken", vault.EncryptToken(key, "access-token"))

	provider := &fakeProvider{}
	if err := groupsync.SyncUserGroups(context.Background(), f.app, key, map[string]groupsync.Provider{"oidc": provider}, f.authentication.Id); err != nil {
		t.Fatal(err)
	}
	if provider.token != "access-token" {
		t.Fatalf("provider called with %q", provider.token)
	}
}

func TestTaskSkips(t *testing.T) {
	for name, c := range map[string]struct {
		entitled bool
		prepare  func(t *testing.T, f *fixture)
	}{
		"suspended users": {true, func(t *testing.T, f *fixture) {
			testutil.Set(t, f.app, f.user, "suspendedAt", types.NowDateTime())
		}},
		"providers with group sync off": {true, func(t *testing.T, f *fixture) {
			testutil.Set(t, f.app, f.provider, "settings", map[string]any{"groupSyncEnabled": false})
		}},
		"authentications without an access token": {true, func(t *testing.T, f *fixture) {
			testutil.Set(t, f.app, f.authentication, "accessToken", "")
		}},
		"workspaces without the entitlement": {false, func(*testing.T, *fixture) {}},
	} {
		t.Run(name, func(t *testing.T) {
			if c.entitled {
				entitle(t)
			}
			f := setup(t, policy.RoleMember)
			c.prepare(t, f)
			provider := &fakeProvider{}
			if err := f.perform(t, provider); err != nil || provider.calls != 0 {
				t.Fatalf("expected no sync: %v, %d calls", err, provider.calls)
			}
		})
	}
}

func TestTaskSkipsProvidersWithoutGroupSync(t *testing.T) {
	entitle(t)
	f := setup(t, policy.RoleMember)
	if err := groupsync.SyncUserGroups(context.Background(), f.app, "", nil, f.authentication.Id); err != nil {
		t.Fatal(err)
	}
}

func TestTaskReturnsProviderErrorsForRetry(t *testing.T) {
	entitle(t)
	f := setup(t, policy.RoleMember)
	unavailable := errors.New("provider unavailable")
	if err := f.perform(t, &fakeProvider{err: unavailable}); !errors.Is(err, unavailable) {
		t.Fatalf("expected the provider's error, got %v", err)
	}
}
