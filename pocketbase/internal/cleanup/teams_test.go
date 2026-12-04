package cleanup_test

import (
	"context"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/cleanup"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// published records the events published to it.
type published []events.Event

func (p *published) Publish(_ core.App, e events.Event) error {
	*p = append(*p, e)
	return nil
}

// workspace fills a team with a record of most kinds that belong to it.
type workspace struct {
	team, user *core.Record
	attachment *core.Record
	ids        map[string][]string // collection -> ids of the team's records
}

func (f *fixture) workspace(t *testing.T, name string) *workspace {
	t.Helper()
	team := testutil.Team(t, f.app, name)
	user := testutil.User(t, f.app, team, strings.ToLower(name)+"@example.com", "admin")
	w := &workspace{team: team, user: user, ids: map[string][]string{}}
	save := func(collection string, data map[string]any) *core.Record {
		rec := f.save(t, collection, data)
		w.ids[collection] = append(w.ids[collection], rec.Id)
		return rec
	}
	w.ids["teams"] = []string{team.Id}
	w.ids["users"] = []string{user.Id}

	collection := save("collections", map[string]any{"name": "Coll", "urlId": "c" + f.uid(), "teamId": team.Id, "createdById": user.Id, "index": "a"})
	doc := save("documents", map[string]any{
		"title": "Doc", "urlId": "d" + f.uid(), "teamId": team.Id, "outlineCollectionId": collection.Id,
		"createdById": user.Id, "lastModifiedById": user.Id, "publishedAt": f.now,
	})
	save("documents", map[string]any{
		"title": "Child", "urlId": "d" + f.uid(), "teamId": team.Id, "outlineCollectionId": collection.Id,
		"parentDocumentId": doc.Id, "createdById": user.Id, "lastModifiedById": user.Id, "deletedAt": f.now,
	})
	save("revisions", map[string]any{"documentId": doc.Id, "userId": user.Id, "title": "Doc", "version": 1})
	save("stars", map[string]any{"documentId": doc.Id, "userId": user.Id, "index": "a"})
	save("pins", map[string]any{"documentId": doc.Id, "outlineCollectionId": collection.Id, "teamId": team.Id, "createdById": user.Id, "index": "a"})
	save("user_permissions", map[string]any{"outlineCollectionId": collection.Id, "userId": user.Id, "createdById": user.Id, "permission": "read_write"})
	group := save("groups", map[string]any{"name": "G", "teamId": team.Id, "createdById": user.Id})
	save("group_users", map[string]any{"groupId": group.Id, "userId": user.Id, "createdById": user.Id})
	save("shares", map[string]any{"documentId": doc.Id, "teamId": team.Id, "userId": user.Id, "urlId": "s" + f.uid()})
	save("comments", map[string]any{"documentId": doc.Id, "createdById": user.Id, "data": map[string]any{"type": "doc"}})
	save("notifications", map[string]any{"userId": user.Id, "actorId": user.Id, "teamId": team.Id, "documentId": doc.Id, "event": "documents.publish"})
	save("file_operations", map[string]any{"type": "export", "state": "complete", "format": "outline-markdown", "key": "k" + f.uid(), "teamId": team.Id, "userId": user.Id})
	save("imports", map[string]any{"name": "imp", "service": "notion", "state": "completed", "input": []any{}, "teamId": team.Id, "createdById": user.Id})
	save("team_domains", map[string]any{"name": strings.ToLower(name) + ".example.com", "teamId": team.Id, "createdById": user.Id})
	hook := save("webhook_subscriptions", map[string]any{"name": "H", "url": "https://example.com", "teamId": team.Id, "createdById": user.Id, "enabled": true, "events": []string{"*"}})
	save("webhook_deliveries", map[string]any{"webhookSubscriptionId": hook.Id, "status": "success"})
	save("apiKeys", map[string]any{"name": "Key", "userId": user.Id, "hash": "h" + f.uid()})
	save("events", map[string]any{"name": "documents.create", "teamId": team.Id, "actorId": user.Id, "documentId": doc.Id})
	save("search_queries", map[string]any{"query": "q", "teamId": team.Id, "userId": user.Id, "source": "app"})
	save("views", map[string]any{"documentId": doc.Id, "userId": user.Id, "count": 1})
	provider := save("authentication_providers", map[string]any{"name": "oidc", "providerId": "p" + f.uid(), "teamId": team.Id, "enabled": true})
	save("user_authentications", map[string]any{"userId": user.Id, "authenticationProviderId": provider.Id, "providerId": "u" + f.uid()})
	auth := save("authentications", map[string]any{"service": "slack", "teamId": team.Id, "userId": user.Id})
	save("integrations", map[string]any{"service": "slack", "type": "post", "teamId": team.Id, "userId": user.Id, "authenticationId": auth.Id})
	w.attachment = save("attachments", map[string]any{
		"teamId": team.Id, "userId": user.Id, "documentId": doc.Id, "key": "uploads/" + user.Id + "/" + f.uid() + "/a.png", "contentType": "image/png", "size": 3,
	})
	return w
}

func (f *fixture) deleteTeam(t *testing.T, team *core.Record) {
	t.Helper()
	f.set(t, team, dbx.Params{"deletedAt": f.ago(31 * day)})
}

func TestDestroyTeam(t *testing.T) {
	f := setup(t)
	storage := files.Register(f.app)
	doomed := f.workspace(t, "Doomed")
	other := f.workspace(t, "Other")
	if err := storage.Store(doomed.attachment.GetString("key"), []byte("png")); err != nil {
		t.Fatal(err)
	}

	// More attachments than a batch, so that none is skipped while deleting.
	for range 150 {
		f.save(t, "attachments", map[string]any{"teamId": doomed.team.Id, "userId": doomed.user.Id, "key": "uploads/x/" + f.uid(), "size": 1})
	}

	// A chain of documents deeper than a batch, which must not cascade down
	// the chain in one transaction.
	parentID := doomed.ids["documents"][0]
	for range 150 {
		parentID = f.save(t, "documents", map[string]any{
			"title": "Nested", "urlId": "d" + f.uid(), "teamId": doomed.team.Id, "parentDocumentId": parentID,
			"createdById": doomed.user.Id, "lastModifiedById": doomed.user.Id,
		}).Id
	}
	deletedIn := map[core.App]int{}
	f.app.OnRecordDelete("documents").BindFunc(func(e *core.RecordEvent) error {
		deletedIn[e.App]++
		return e.Next()
	})

	// The account of the team's only user goes with it; an account that
	// another workspace uses stays.
	auth.RegisterAccountCleanup(f.app)
	testutil.Session(t, f.app, doomed.user)
	testutil.Session(t, f.app, other.user)
	shared := f.save(t, "users", map[string]any{
		"name": "Both", "email": "both@example.com", "teamId": doomed.team.Id, "role": "member", "accountId": other.user.GetString("accountId"),
	})
	doomed.ids["users"] = append(doomed.ids["users"], shared.Id)

	// should error when trying to destroy undeleted team
	var pub published
	if err := cleanup.DestroyTeam(context.Background(), f.app, &pub, doomed.team.Id); err == nil || !strings.Contains(err.Error(), "delete it and try again") {
		t.Fatalf("destroying an undeleted team: %v", err)
	}

	f.deleteTeam(t, doomed.team)
	if err := cleanup.DestroyTeam(context.Background(), f.app, &pub, doomed.team.Id); err != nil {
		t.Fatal(err)
	}

	// should destroy related data, attachments (and their files) and imports
	for collection, ids := range doomed.ids {
		for _, id := range ids {
			if f.exists(t, collection, id) {
				t.Errorf("%s %s of the destroyed team was kept", collection, id)
			}
		}
	}
	if n, _ := f.app.CountRecords("attachments", dbx.HashExp{"teamId": doomed.team.Id}); n != 0 {
		t.Errorf("%d attachments of the destroyed team were kept", n)
	}
	if ok, _ := storage.Exists(doomed.attachment.GetString("key")); ok {
		t.Error("the attachment's file was kept")
	}
	if n, _ := f.app.CountRecords("documents", dbx.HashExp{"teamId": doomed.team.Id}); n != 0 {
		t.Errorf("%d documents of the destroyed team were kept", n)
	}
	for _, n := range deletedIn {
		if n > cleanup.TeamBatch {
			t.Errorf("one transaction deleted %d documents, more than a batch", n)
		}
	}

	// should not destroy unrelated data
	for collection, ids := range other.ids {
		for _, id := range ids {
			if !f.exists(t, collection, id) {
				t.Errorf("%s %s of another team was destroyed", collection, id)
			}
		}
	}

	if f.exists(t, auth.AccountsCollection, doomed.user.GetString("accountId")) {
		t.Error("kept the account of the destroyed team's user")
	}
	if !f.exists(t, auth.AccountsCollection, other.user.GetString("accountId")) {
		t.Error("deleted the account of a user of another team")
	}

	// A teams.destroy event is recorded and published.
	if len(pub) != 1 || pub[0].Name != "teams.destroy" || pub[0].ModelID != doomed.team.Id {
		t.Fatalf("published %+v", pub)
	}
	if n, _ := f.app.CountRecords("events", dbx.HashExp{"name": "teams.destroy", "modelId": doomed.team.Id}); n != 1 {
		t.Fatalf("%d teams.destroy events", n)
	}
}

// CleanupDeletedTeamTask.test.ts
func TestCleanupDeletedTeam(t *testing.T) {
	f := setup(t)
	first := testutil.Team(t, f.app, "First")
	second := testutil.Team(t, f.app, "Second")
	f.deleteTeam(t, first)
	f.deleteTeam(t, second)
	var pub published

	// should skip the team when another team is in progress
	cleanup.Destroying.Lock()
	err := cleanup.CleanupDeletedTeam(context.Background(), f.app, &pub, first.Id)
	cleanup.Destroying.Unlock()
	if err != nil || !f.exists(t, "teams", first.Id) {
		t.Fatalf("a team was destroyed while another was in progress: %v", err)
	}

	// should destroy the team when no other team is in progress, and use
	// the same lock for every team
	for _, team := range []*core.Record{first, second} {
		if err := cleanup.CleanupDeletedTeam(context.Background(), f.app, &pub, team.Id); err != nil {
			t.Fatal(err)
		}
		if f.exists(t, "teams", team.Id) {
			t.Fatalf("team %s was kept", team.GetString("name"))
		}
	}
}

// CleanupDeletedTeamsTask schedules teams deleted more than 30 days ago.
func TestScheduleDeletedTeams(t *testing.T) {
	f := setup(t)
	old := testutil.Team(t, f.app, "Old")
	f.deleteTeam(t, old)
	recent := testutil.Team(t, f.app, "Recent")
	f.set(t, recent, dbx.Params{"deletedAt": f.ago(29 * day)})

	q := jobs.New(f.app, jobs.Config{})
	for range 2 {
		if err := cleanup.ScheduleDeletedTeams(f.app, q, f.now, 100); err != nil {
			t.Fatal(err)
		}
	}
	var keys []string
	err := f.app.DB().Select("key").From("_jobs").Where(dbx.HashExp{"name": cleanup.CleanupDeletedTeamTask}).Column(&keys)
	if err != nil || len(keys) != 1 || keys[0] != old.Id {
		t.Fatalf("scheduled %v, %v", keys, err)
	}
}
