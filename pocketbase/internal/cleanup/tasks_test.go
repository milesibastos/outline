package cleanup_test

import (
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/cleanup"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

type fixture struct {
	app   core.App
	team  *core.Record
	admin *core.Record
	now   time.Time
	seq   int
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	team := testutil.Team(t, app, "Team")
	return &fixture{app: app, team: team, admin: testutil.User(t, app, team, "admin@example.com", "admin"), now: time.Now()}
}

// ago is the fixture's now minus d.
func (f *fixture) ago(d time.Duration) time.Time { return f.now.Add(-d) }

const day = 24 * time.Hour

// set writes fields of a record with SQL, so that autodate fields such as
// createdAt can be backdated.
func (f *fixture) set(t *testing.T, rec *core.Record, fields dbx.Params) {
	t.Helper()
	for k, v := range fields {
		if tm, ok := v.(time.Time); ok {
			fields[k] = cleanup.DateTime(tm)
		}
	}
	if _, err := f.app.DB().Update(rec.Collection().Name, fields, dbx.HashExp{"id": rec.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) save(t *testing.T, collection string, data map[string]any) *core.Record {
	t.Helper()
	return testutil.Save(t, f.app, collection, data)
}

// createdAt saves a record and backdates its creation to at.
func (f *fixture) createdAt(t *testing.T, collection string, at time.Time, data map[string]any) *core.Record {
	t.Helper()
	rec := f.save(t, collection, data)
	f.set(t, rec, dbx.Params{"createdAt": at})
	return rec
}

func (f *fixture) exists(t *testing.T, collection, id string) bool {
	t.Helper()
	n, err := f.app.CountRecords(collection, dbx.HashExp{"id": id})
	if err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func (f *fixture) get(t *testing.T, collection, id string) *core.Record {
	t.Helper()
	rec, err := f.app.FindRecordById(collection, id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func (f *fixture) uid() string {
	f.seq++
	return fmt.Sprintf("%d", f.seq)
}

// --- CleanupDeletedDocumentsTask.test.ts --------------------------------------

func (f *fixture) document(t *testing.T, data map[string]any) *core.Record {
	t.Helper()
	base := map[string]any{"title": "Doc", "urlId": "url" + f.uid(), "teamId": f.team.Id, "createdById": f.admin.Id, "lastModifiedById": f.admin.Id}
	maps.Copy(base, data)
	return f.save(t, "documents", base)
}

func TestDeleteTrashedDocuments(t *testing.T) {
	f := setup(t)
	published := f.now
	active := f.document(t, map[string]any{"publishedAt": published})
	recent := f.document(t, map[string]any{"publishedAt": published, "deletedAt": f.ago(29 * day)})
	old := f.document(t, map[string]any{"publishedAt": published, "deletedAt": f.ago(31 * day)})
	draft := f.document(t, map[string]any{"deletedAt": f.ago(31 * day)})

	n, err := cleanup.DeleteTrashedDocuments(context.Background(), f.app, &testutil.Jobs{}, f.now, 100)
	if err != nil || n != 2 {
		t.Fatalf("deleted %d, %v", n, err)
	}

	// Documents not deleted, or deleted less than 30 days ago, stay.
	if !f.exists(t, "documents", active.Id) || !f.exists(t, "documents", recent.Id) {
		t.Fatal("a document outside the cutoff was destroyed")
	}

	// Published and draft documents deleted more than 30 days ago go.
	if f.exists(t, "documents", old.Id) || f.exists(t, "documents", draft.Id) {
		t.Fatal("a document deleted more than 30 days ago was kept")
	}
}

// --- CleanupDemotedUserTask.test.ts -------------------------------------------

func (f *fixture) apiKey(t *testing.T, user *core.Record) *core.Record {
	t.Helper()
	return f.save(t, "apiKeys", map[string]any{"name": "Key", "userId": user.Id, "hash": "hash" + f.uid()})
}

func (f *fixture) webhook(t *testing.T, user *core.Record) *core.Record {
	t.Helper()
	return f.save(t, "webhook_subscriptions", map[string]any{
		"name": "Hook", "url": "https://example.com/hook", "teamId": f.team.Id, "createdById": user.Id,
		"enabled": true, "events": []string{"*"},
	})
}

func TestCleanupDemotedUser(t *testing.T) {
	f := setup(t)
	suspended := testutil.User(t, f.app, f.team, "suspended@example.com", "member")
	f.set(t, suspended, dbx.Params{"suspendedAt": f.now, "suspendedById": f.admin.Id})
	member := testutil.User(t, f.app, f.team, "member@example.com", "member")
	viewer := testutil.User(t, f.app, f.team, "viewer@example.com", "viewer")

	keys := map[string]*core.Record{}
	hooks := map[string]*core.Record{}
	for _, u := range []*core.Record{suspended, member, viewer, f.admin} {
		keys[u.Id] = f.apiKey(t, u)
		hooks[u.Id] = f.webhook(t, u)
		if err := cleanup.CleanupDemotedUser(context.Background(), f.app, u.Id); err != nil {
			t.Fatal(err)
		}
	}

	keyDeleted := func(u *core.Record) bool { return f.get(t, "apiKeys", keys[u.Id].Id).GetString("deletedAt") != "" }
	hookEnabled := func(u *core.Record) bool { return f.get(t, "webhook_subscriptions", hooks[u.Id].Id).GetBool("enabled") }

	// should delete api keys for suspended user
	if !keyDeleted(suspended) {
		t.Error("the suspended user's API key was kept")
	}

	// should retain api keys for viewer, member (and admin)
	for _, u := range []*core.Record{viewer, member, f.admin} {
		if keyDeleted(u) {
			t.Errorf("the API key of %s was deleted", u.GetString("email"))
		}
	}

	// should disable webhooks for suspended user and member
	for _, u := range []*core.Record{suspended, member} {
		if hookEnabled(u) {
			t.Errorf("the webhook of %s was kept enabled", u.GetString("email"))
		}
	}

	// should retain webhooks for admin
	if !hookEnabled(f.admin) {
		t.Error("the admin's webhook was disabled")
	}

	// A missing user is ignored.
	if err := cleanup.CleanupDemotedUser(context.Background(), f.app, "missing"); err != nil {
		t.Fatal(err)
	}

	// So is a deleted one, which Outline's paranoid findByPk does not find.
	deleted := testutil.User(t, f.app, f.team, "deleted@example.com", "member")
	deletedHook := f.webhook(t, deleted)
	f.set(t, deleted, dbx.Params{"deletedAt": f.now})
	if err := cleanup.CleanupDemotedUser(context.Background(), f.app, deleted.Id); err != nil {
		t.Fatal(err)
	}
	if !f.get(t, "webhook_subscriptions", deletedHook.Id).GetBool("enabled") {
		t.Error("the deleted user's webhook was disabled")
	}
}

// A user of a suspended workspace counts as suspended (User.isSuspended).
func TestCleanupDemotedUserSuspendedTeam(t *testing.T) {
	f := setup(t)
	f.set(t, f.team, dbx.Params{"suspendedAt": f.now})
	key := f.apiKey(t, f.admin)
	if err := cleanup.CleanupDemotedUser(context.Background(), f.app, f.admin.Id); err != nil {
		t.Fatal(err)
	}
	if f.get(t, "apiKeys", key.Id).GetString("deletedAt") == "" {
		t.Error("the key of an admin of a suspended workspace was kept")
	}
}

func TestCleanupDemotedUserTeamDisallowsMemberKeys(t *testing.T) {
	f := setup(t)
	f.team.Set("preferences", map[string]any{"membersCanCreateApiKey": false})
	if err := f.app.Save(f.team); err != nil {
		t.Fatal(err)
	}
	member := testutil.User(t, f.app, f.team, "member@example.com", "member")
	memberKey, adminKey := f.apiKey(t, member), f.apiKey(t, f.admin)
	for _, u := range []*core.Record{member, f.admin} {
		if err := cleanup.CleanupDemotedUser(context.Background(), f.app, u.Id); err != nil {
			t.Fatal(err)
		}
	}
	if f.get(t, "apiKeys", memberKey.Id).GetString("deletedAt") == "" {
		t.Error("the member's key was kept although members may not create keys")
	}
	if f.get(t, "apiKeys", adminKey.Id).GetString("deletedAt") != "" {
		t.Error("the admin's key was deleted")
	}
}

// --- CleanupDocumentInsightsTask.test.ts --------------------------------------

func TestCleanupDocumentInsights(t *testing.T) {
	f := setup(t)
	doc := f.document(t, map[string]any{"publishedAt": f.now})
	insight := func(at time.Time) *core.Record {
		return f.save(t, "document_insights", map[string]any{
			"documentId": doc.Id, "teamId": f.team.Id, "date": at.UTC().Truncate(day), "period": "day", "viewCount": 1,
		})
	}
	old, recent := insight(f.ago(400*day)), insight(f.ago(5*day))

	if err := cleanup.RunPruneTask(context.Background(), f.app, "CleanupDocumentInsightsTask", f.now); err != nil {
		t.Fatal(err)
	}
	if f.exists(t, "document_insights", old.Id) || !f.exists(t, "document_insights", recent.Id) {
		t.Fatal("expected only the row older than the retention window deleted")
	}
}

// --- CleanupDynamicOAuthClientsTask.test.ts -----------------------------------

func (f *fixture) oauthClient(t *testing.T, clientID string, created time.Time, data map[string]any) *core.Record {
	t.Helper()
	base := map[string]any{"name": "Client", "clientId": clientID, "clientSecret": "secret", "redirectUris": []string{"https://example.com/cb"}}
	maps.Copy(base, data)
	return f.createdAt(t, "oauth_clients", created, base)
}

func (f *fixture) dynamicClient(t *testing.T, created time.Time, data map[string]any) *core.Record {
	return f.oauthClient(t, "dynamic"+f.uid(), created, data)
}

func (f *fixture) metadataClient(t *testing.T, created time.Time, data map[string]any) *core.Record {
	return f.oauthClient(t, "https://example.com/client"+f.uid()+".json", created, data)
}

func (f *fixture) oauthAuthentication(t *testing.T, client *core.Record, accessExpires, refreshExpires time.Time) {
	t.Helper()
	id := f.uid()
	f.save(t, "oauth_authentications", map[string]any{
		"oauthClientId": client.Id, "userId": f.admin.Id, "scope": []string{"read"},
		"accessTokenHash": "access" + id, "refreshTokenHash": "refresh" + id,
		"accessTokenExpiresAt": accessExpires, "refreshTokenExpiresAt": refreshExpires,
	})
}

func TestDeleteDynamicOAuthClients(t *testing.T) {
	f := setup(t)
	storage := files.NewStorage(f.app, "")

	neverUsedOld := f.dynamicClient(t, f.ago(3*day), nil)
	neverUsedNew := f.dynamicClient(t, f.ago(time.Hour), nil)
	inactive := f.dynamicClient(t, f.ago(60*day), map[string]any{"lastActiveAt": f.ago(31 * day)})
	active := f.dynamicClient(t, f.ago(60*day), map[string]any{"lastActiveAt": f.ago(29 * day)})
	recentlyActiveOld := f.dynamicClient(t, f.ago(365*day), map[string]any{"lastActiveAt": f.ago(time.Hour)})

	// Clients made by a user are never cleaned up.
	userMade := f.dynamicClient(t, f.ago(365*day), map[string]any{"createdById": f.admin.Id, "teamId": f.team.Id})

	withActiveTokens := f.metadataClient(t, f.ago(90*day), map[string]any{"lastActiveAt": f.ago(45 * day)})
	f.oauthAuthentication(t, withActiveTokens, f.now.Add(time.Hour), f.now.Add(30*day))
	withExpiredTokens := f.metadataClient(t, f.ago(90*day), nil)
	f.oauthAuthentication(t, withExpiredTokens, f.ago(2*day), f.ago(day))
	withoutTokens := f.metadataClient(t, f.ago(3*day), nil)
	newWithoutTokens := f.metadataClient(t, f.ago(time.Hour), nil)

	// should delete the logo of a deleted client
	logo := f.metadataClient(t, f.ago(3*day), nil)
	logoKey := "public/oauth-clients/" + logo.Id + "/" + fmt.Sprintf("%064x", 0xb) + ".png"
	f.set(t, logo, dbx.Params{"avatarUrl": files.URLForKey(logoKey)})
	if err := storage.Store(logoKey, []byte("png")); err != nil {
		t.Fatal(err)
	}

	n, err := cleanup.DeleteDynamicOAuthClients(context.Background(), f.app, storage, f.now, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*core.Record{neverUsedOld, inactive, withExpiredTokens, withoutTokens, logo} {
		if f.exists(t, "oauth_clients", c.Id) {
			t.Errorf("client %s was kept", c.GetString("clientId"))
		}
	}
	for _, c := range []*core.Record{neverUsedNew, active, recentlyActiveOld, userMade, withActiveTokens, newWithoutTokens} {
		if !f.exists(t, "oauth_clients", c.Id) {
			t.Errorf("client %s was deleted", c.GetString("clientId"))
		}
	}
	if n != 5 {
		t.Errorf("deleted %d clients, want 5", n)
	}

	// The expired client's authentication went with it.
	if c, _ := f.app.CountRecords("oauth_authentications", dbx.HashExp{"oauthClientId": withExpiredTokens.Id}); c != 0 {
		t.Error("the deleted client's authentications were kept")
	}
	if ok, _ := storage.Exists(logoKey); ok {
		t.Error("the deleted client's logo was kept")
	}
}

// should only run delete hooks for clients within the limit
func TestDeleteDynamicOAuthClientsLimit(t *testing.T) {
	f := setup(t)
	for range 3 {
		f.dynamicClient(t, f.ago(3*day), nil)
	}
	n, err := cleanup.DeleteDynamicOAuthClients(context.Background(), f.app, files.NewStorage(f.app, ""), f.now, 1)
	if err != nil || n != 1 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	if c, _ := f.app.CountRecords("oauth_clients"); c != 2 {
		t.Fatalf("%d clients left, want 2", c)
	}
}

func TestOAuthClientLogoKey(t *testing.T) {
	key := "public/oauth-clients/c1/" + fmt.Sprintf("%064x", 1) + ".png"
	for url, want := range map[string]string{
		files.URLForKey(key):           key,
		"https://example.com/logo.png": "",

		// Another client's logo, a name that is not a hash, a URL this
		// installation did not build.
		files.URLForKey("public/oauth-clients/c2/" + fmt.Sprintf("%064x", 1) + ".png"): "",
		files.URLForKey("public/oauth-clients/c1/logo.png"):                            "",
		"https://evil.example.com/" + key:                                              "",
	} {
		if got := cleanup.OAuthClientLogoKey("c1", url); got != want {
			t.Errorf("%q: got %q, want %q", url, got, want)
		}
	}
}

// --- CleanupExpiredFileOperationsTask.test.ts, ErrorTimedOutFileOperationsTask.test.ts

func (f *fixture) fileOperation(t *testing.T, state string, created time.Time) *core.Record {
	t.Helper()
	return f.createdAt(t, "file_operations", created, map[string]any{
		"type": "export", "state": state, "format": "outline-markdown", "key": "uploads/export" + f.uid() + ".zip",
		"teamId": f.team.Id, "userId": f.admin.Id,
	})
}

func TestExpireFileOperations(t *testing.T) {
	f := setup(t)
	storage := files.NewStorage(f.app, "")
	old := f.fileOperation(t, "complete", f.ago(15*day+time.Minute))
	notYet := f.fileOperation(t, "complete", f.ago(14*day))
	fresh := f.fileOperation(t, "complete", f.now)
	if err := storage.Store(old.GetString("key"), []byte("zip")); err != nil {
		t.Fatal(err)
	}

	n, err := cleanup.ExpireFileOperations(context.Background(), f.app, storage, f.now, 100)
	if err != nil || n != 1 {
		t.Fatalf("expired %d, %v", n, err)
	}
	if got := f.get(t, "file_operations", old.Id).GetString("state"); got != "expired" {
		t.Fatalf("the 15-day-old export is %q", got)
	}
	for _, op := range []*core.Record{notYet, fresh} {
		if got := f.get(t, "file_operations", op.Id).GetString("state"); got != "complete" {
			t.Fatalf("a recent export is %q", got)
		}
	}
	if ok, _ := storage.Exists(old.GetString("key")); ok {
		t.Fatal("the expired export's file was kept")
	}

	// Expired operations are not expired again.
	if n, err := cleanup.ExpireFileOperations(context.Background(), f.app, storage, f.now, 100); err != nil || n != 0 {
		t.Fatalf("second run expired %d, %v", n, err)
	}
}

func TestErrorTimedOutFileOperations(t *testing.T) {
	f := setup(t)
	stuck := f.fileOperation(t, "creating", f.ago(13*time.Hour))
	uploading := f.fileOperation(t, "uploading", f.ago(13*time.Hour))
	complete := f.fileOperation(t, "complete", f.ago(13*time.Hour))
	recent := f.fileOperation(t, "creating", f.ago(11*time.Hour))

	n, err := cleanup.ErrorTimedOutFileOperations(f.app, f.now, 100)
	if err != nil || n != 2 {
		t.Fatalf("errored %d, %v", n, err)
	}
	for id, want := range map[string]string{stuck.Id: "error", uploading.Id: "error", complete.Id: "complete", recent.Id: "creating"} {
		op := f.get(t, "file_operations", id)
		if got := op.GetString("state"); got != want {
			t.Errorf("state %q, want %q", got, want)
		}
		if want == "error" && op.GetString("error") != "Timed out" {
			t.Errorf("error %q", op.GetString("error"))
		}
	}
}

// --- ErrorTimedOutImportsTask.test.ts, CleanupOldImportsTask ------------------

func (f *fixture) importRecord(t *testing.T, state string, created time.Time) *core.Record {
	t.Helper()
	return f.createdAt(t, "imports", created, map[string]any{
		"name": "testImport", "service": "notion", "state": state, "input": []any{},
		"teamId": f.team.Id, "createdById": f.admin.Id,
	})
}

func (f *fixture) importTask(t *testing.T, imp *core.Record, state string, created time.Time) *core.Record {
	t.Helper()
	return f.createdAt(t, "import_tasks", created, map[string]any{
		"importId": imp.Id, "state": state, "phase": "bootstrap", "input": []any{}, "output": []any{},
	})
}

func TestErrorTimedOutImports(t *testing.T) {
	f := setup(t)
	imp := f.importRecord(t, "in_progress", f.ago(2*day))
	oldTask := f.importTask(t, imp, "in_progress", f.ago(25*time.Hour))
	oldTask2 := f.importTask(t, imp, "created", f.ago(26*time.Hour))
	recentTask := f.importTask(t, imp, "in_progress", f.ago(time.Hour))

	canceled := f.importRecord(t, "canceled", f.ago(2*day))
	canceledTask := f.importTask(t, canceled, "created", f.ago(25*time.Hour))

	n, err := cleanup.ErrorTimedOutImports(f.app, f.now, 100)
	if err != nil || n != 1 {
		t.Fatalf("errored %d imports, %v", n, err)
	}
	for _, task := range []*core.Record{oldTask, oldTask2} {
		got := f.get(t, "import_tasks", task.Id)
		if got.GetString("state") != "errored" || got.GetString("error") != "Timed out" {
			t.Fatalf("old task: %q, %q", got.GetString("state"), got.GetString("error"))
		}
		if got.GetString("input") != "[]" {
			t.Fatalf("the task's input changed: %s", got.GetString("input"))
		}
	}
	if got := f.get(t, "import_tasks", recentTask.Id).GetString("state"); got != "in_progress" {
		t.Fatalf("the recent task is %q", got)
	}
	got := f.get(t, "imports", imp.Id)
	if got.GetString("state") != "errored" || got.GetString("error") != "Timed out" || got.GetString("name") != "testImport" {
		t.Fatalf("import: %q, %q, %q", got.GetString("state"), got.GetString("error"), got.GetString("name"))
	}

	// should not error import tasks of a canceled import
	if got := f.get(t, "import_tasks", canceledTask.Id).GetString("state"); got != "created" {
		t.Fatalf("the canceled import's task is %q", got)
	}
	if got := f.get(t, "imports", canceled.Id).GetString("state"); got != "canceled" {
		t.Fatalf("the canceled import is %q", got)
	}
}

// An import that already errored keeps its own error; its stuck task is
// still marked errored.
func TestErrorTimedOutImportsKeepsTerminalImport(t *testing.T) {
	f := setup(t)
	errored := f.importRecord(t, "errored", f.ago(2*day))
	f.set(t, errored, dbx.Params{"error": "Invalid token"})
	task := f.importTask(t, errored, "created", f.ago(25*time.Hour))

	n, err := cleanup.ErrorTimedOutImports(f.app, f.now, 100)
	if err != nil || n != 0 {
		t.Fatalf("errored %d imports, %v", n, err)
	}
	if got := f.get(t, "imports", errored.Id).GetString("error"); got != "Invalid token" {
		t.Fatalf("the import's error became %q", got)
	}
	if got := f.get(t, "import_tasks", task.Id).GetString("state"); got != "errored" {
		t.Fatalf("the stuck task is %q", got)
	}
}

func TestDeleteOldImportTasks(t *testing.T) {
	f := setup(t)
	done := f.importRecord(t, "completed", f.ago(2*day))
	doneTasks := []*core.Record{f.importTask(t, done, "completed", f.ago(2*day)), f.importTask(t, done, "completed", f.ago(2*day))}
	recent := f.importRecord(t, "errored", f.ago(time.Hour))
	recentTask := f.importTask(t, recent, "errored", f.ago(time.Hour))
	running := f.importRecord(t, "in_progress", f.ago(2*day))
	runningTask := f.importTask(t, running, "in_progress", f.ago(2*day))

	n, err := cleanup.DeleteOldImportTasks(context.Background(), f.app, f.now)
	if err != nil || n != 2 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	for _, task := range doneTasks {
		if f.exists(t, "import_tasks", task.Id) {
			t.Fatal("a finished import's task was kept")
		}
	}
	if !f.exists(t, "import_tasks", recentTask.Id) || !f.exists(t, "import_tasks", runningTask.Id) {
		t.Fatal("a task of a recent or running import was deleted")
	}

	// The import itself stays.
	if !f.exists(t, "imports", done.Id) {
		t.Fatal("the import was deleted")
	}
}

// --- CleanupWebhookDeliveriesTask.test.ts, CleanupOldNotificationsTask -------

func TestCleanupWebhookDeliveries(t *testing.T) {
	f := setup(t)
	hook := f.webhook(t, f.admin)
	delivery := func(age time.Duration) *core.Record {
		return f.createdAt(t, "webhook_deliveries", f.ago(age), map[string]any{"webhookSubscriptionId": hook.Id, "status": "success"})
	}
	brandNew, newish, old := delivery(0), delivery(5*day), delivery(8*day)

	if err := cleanup.RunPruneTask(context.Background(), f.app, "CleanupWebhookDeliveriesTask", f.now); err != nil {
		t.Fatal(err)
	}
	if !f.exists(t, "webhook_deliveries", brandNew.Id) || !f.exists(t, "webhook_deliveries", newish.Id) {
		t.Fatal("a delivery younger than a week was deleted")
	}
	if f.exists(t, "webhook_deliveries", old.Id) {
		t.Fatal("a delivery older than a week was kept")
	}
}

func TestCleanupOldNotifications(t *testing.T) {
	f := setup(t)
	notification := func(age time.Duration, viewed bool) *core.Record {
		data := map[string]any{"userId": f.admin.Id, "teamId": f.team.Id, "event": "documents.publish"}
		if viewed {
			data["viewedAt"] = f.ago(age)
		}
		return f.createdAt(t, "notifications", f.ago(age), data)
	}
	yearOld := notification(370*day, false)
	viewedHalfYear := notification(190*day, true)
	unviewedHalfYear := notification(190*day, false)
	viewedRecent := notification(30*day, true)

	if err := cleanup.RunPruneTask(context.Background(), f.app, "CleanupOldNotificationsTask", f.now); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{yearOld.Id: false, viewedHalfYear.Id: false, unviewedHalfYear.Id: true, viewedRecent.Id: true} {
		if got := f.exists(t, "notifications", id); got != want {
			t.Errorf("notification %s exists = %v, want %v", id, got, want)
		}
	}
}
