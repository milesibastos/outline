package users_test

import (
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/cleanup"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/users"
)

// These tests mirror server/queues/processors/UserCreatedProcessor.test.ts,
// UserDeletedProcessor.test.ts and UserUpdatedProcessor.test.ts, and cover
// UserDemotedProcessor and UserSuspendedProcessor, which have no tests in
// Outline. Each test publishes an event and waits for the processors.

type processorFixture struct {
	app   core.App
	queue *jobs.Queue
	team  *core.Record
	user  *core.Record
	admin *core.Record
}

func setupProcessors(t *testing.T) *processorFixture {
	t.Helper()
	app := testutil.App(t)

	// Scheduled emails are queued on a queue that never runs them.
	settings := app.Settings()
	settings.SMTP.Enabled = true
	settings.SMTP.Host = "smtp.example.com"
	settings.SMTP.Port = 587
	if err := app.Save(settings); err != nil {
		t.Fatal(err)
	}
	mail.Register(app, jobs.New(app, jobs.Config{}))

	q := jobs.New(app, jobs.Config{PollInterval: 10 * time.Millisecond})
	users.RegisterProcessors(q, auth.Config{URL: "https://docs.example.com"})
	if err := q.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.Stop)

	f := &processorFixture{app: app, queue: q, team: testutil.Team(t, app, "Acme")}
	f.user = testutil.Save(t, app, "users", map[string]any{
		"name": "Ada", "email": "ada@example.com", "teamId": f.team.Id, "role": "member", "lastActiveAt": types.NowDateTime(),
	})
	f.admin = testutil.Save(t, app, "users", map[string]any{
		"name": "Admin", "email": "admin@example.com", "teamId": f.team.Id, "role": "admin", "lastActiveAt": types.NowDateTime(),
	})
	return f
}

// processorNames are the jobs that publish waits for; the tasks they queue
// have no handler here and stay queued.
var processorNames = []any{"UserCreatedProcessor", "UserDeletedProcessor", "UserDemotedProcessor", "UserSuspendedProcessor", "UserUpdatedProcessor"}

// publish publishes an event about user and waits for the processors.
func (f *processorFixture) publish(t *testing.T, name string, user *core.Record, changes *events.Changes) {
	t.Helper()
	ev := events.Event{Name: name, UserID: user.Id, ActorID: user.Id, TeamID: user.GetString("teamId"), IP: "127.0.0.1", Changes: changes}
	if err := f.queue.Publish(f.app, ev); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if testutil.Count(t, f.app, jobs.Collection, dbx.In("name", processorNames...)) == 0 {
			return
		}
	}
	t.Fatal("the processors did not finish")
}

// queued returns the payloads of the queued jobs of a task whose payload
// contains match.
func (f *processorFixture) queued(t *testing.T, task, match string) []string {
	t.Helper()
	var payloads []string
	err := f.app.DB().Select("payload").From(jobs.Collection).
		Where(dbx.HashExp{"name": task}).AndWhere(dbx.Like("payload", match)).
		Column(&payloads)
	if err != nil {
		t.Fatal(err)
	}
	return payloads
}

func (f *processorFixture) reload(t *testing.T, r *core.Record) *core.Record {
	t.Helper()
	fresh, err := f.app.FindRecordById(r.Collection(), r.Id)
	if err != nil {
		t.Fatal(err)
	}
	return fresh
}

func TestUserCreatedProcessor(t *testing.T) {
	t.Run("sends a welcome email when an invite is accepted", func(t *testing.T) {
		f := setupProcessors(t)
		f.publish(t, "users.invite_accepted", f.user, nil)
		emails := f.queued(t, "EmailTask", "WelcomeEmail")
		if len(emails) != 1 {
			t.Fatalf("%d welcome emails queued", len(emails))
		}
		for _, want := range []string{`"to":"ada@example.com"`, `"role":"member"`, `"teamUrl":"https://docs.example.com"`} {
			if !strings.Contains(emails[0], want) {
				t.Errorf("email %s lacks %s", emails[0], want)
			}
		}
	})

	t.Run("sends a welcome email to a new user", func(t *testing.T) {
		f := setupProcessors(t)
		f.publish(t, "users.create", f.user, nil)
		if n := len(f.queued(t, "EmailTask", "WelcomeEmail")); n != 1 {
			t.Fatalf("%d welcome emails queued", n)
		}
	})

	t.Run("does not send a welcome email when an invite is created", func(t *testing.T) {
		f := setupProcessors(t)
		invite := testutil.Save(t, f.app, "users", map[string]any{
			"name": "Invited", "email": "invited@example.com", "teamId": f.team.Id, "role": "member", "invitedById": f.admin.Id,
		})
		f.publish(t, "users.create", invite, nil)
		if n := len(f.queued(t, "EmailTask", "WelcomeEmail")); n != 0 {
			t.Fatalf("%d welcome emails queued", n)
		}
	})
}

func TestUserDeletedProcessor(t *testing.T) {
	t.Run("removes relationships", func(t *testing.T) {
		f := setupProcessors(t)
		provider := testutil.Save(t, f.app, "authentication_providers", map[string]any{
			"name": "google", "providerId": "acme.com", "teamId": f.team.Id, "enabled": true,
		})
		testutil.Save(t, f.app, "user_authentications", map[string]any{
			"userId": f.user.Id, "authenticationProviderId": provider.Id, "providerId": "ada", "scopes": []string{},
		})
		group := testutil.Save(t, f.app, "groups", map[string]any{"name": "G", "teamId": f.team.Id, "createdById": f.admin.Id})
		testutil.Save(t, f.app, "group_users", map[string]any{"groupId": group.Id, "userId": f.user.Id, "createdById": f.admin.Id})
		collection := testutil.Collection(t, f.app, f.admin, "Docs", "read_write")
		testutil.Save(t, f.app, "stars", map[string]any{"userId": f.user.Id, "outlineCollectionId": collection.Id, "index": "a"})
		testutil.Save(t, f.app, "subscriptions", map[string]any{"userId": f.user.Id, "outlineCollectionId": collection.Id, "event": "documents.update"})
		key := testutil.Save(t, f.app, "apiKeys", map[string]any{"name": "Key", "userId": f.user.Id, "hash": "hash"})
		otherKey := testutil.Save(t, f.app, "apiKeys", map[string]any{"name": "Key", "userId": f.admin.Id, "hash": "other"})

		f.publish(t, "users.delete", f.user, nil)

		byUser := dbx.HashExp{"userId": f.user.Id}
		for _, c := range []string{"user_authentications", "group_users", "stars"} {
			if n := testutil.Count(t, f.app, c, byUser); n != 0 {
				t.Errorf("%d %s left", n, c)
			}
		}
		if n := testutil.Count(t, f.app, "subscriptions", byUser, dbx.HashExp{"deletedAt": ""}); n != 0 {
			t.Errorf("%d subscriptions left", n)
		}
		if f.reload(t, key).GetDateTime("deletedAt").IsZero() {
			t.Error("the API key was not deleted")
		}
		if !f.reload(t, otherKey).GetDateTime("deletedAt").IsZero() {
			t.Error("deleted another user's API key")
		}
	})

	t.Run("disables webhook subscriptions created by the user", func(t *testing.T) {
		f := setupProcessors(t)
		hook := testutil.Save(t, f.app, "webhook_subscriptions", map[string]any{
			"name": "Hook", "url": "https://example.com/hook", "teamId": f.team.Id, "createdById": f.user.Id,
			"enabled": true, "events": []string{"*"},
		})
		f.publish(t, "users.delete", f.user, nil)
		if f.reload(t, hook).GetBool("enabled") {
			t.Fatal("the webhook is still enabled")
		}
	})

	t.Run("turns the personal collection into a private collection", func(t *testing.T) {
		f := setupProcessors(t)
		personal := testutil.Save(t, f.app, "collections", map[string]any{
			"name": "Ada's", "teamId": f.team.Id, "createdById": f.user.Id, "ownerId": f.user.Id, "permission": "",
		})
		f.publish(t, "users.delete", f.user, nil)

		c := f.reload(t, personal)
		if c.GetString("ownerId") != "" || c.GetString("permission") != "" {
			t.Fatalf("ownerId %q, permission %q", c.GetString("ownerId"), c.GetString("permission"))
		}
		actor, err := policy.ActorFor(f.app, f.admin)
		if err != nil {
			t.Fatal(err)
		}
		loaded, err := policy.LoadCollection(f.app, actor, c)
		if err != nil {
			t.Fatal(err)
		}
		for _, action := range []string{"read", "manageUsers"} {
			if !policy.CanCollection(actor, action, loaded) {
				t.Errorf("the admin cannot %s the collection", action)
			}
		}
	})

	t.Run("removes the user from document owners", func(t *testing.T) {
		f := setupProcessors(t)
		other := testutil.User(t, f.app, f.team, "other@example.com", "member")
		collection := testutil.Collection(t, f.app, f.admin, "Docs", "read_write")
		doc := testutil.Document(t, f.app, collection, f.admin, "Doc", map[string]any{"ownerIds": []string{f.user.Id, other.Id}})
		deleted := testutil.Document(t, f.app, collection, f.admin, "Deleted", map[string]any{
			"ownerIds": []string{f.user.Id}, "deletedAt": types.NowDateTime(),
		})
		updatedAt := f.reload(t, doc).GetString("updatedAt")

		f.publish(t, "users.delete", f.user, nil)

		fresh := f.reload(t, doc)
		if got := fresh.GetStringSlice("ownerIds"); len(got) != 1 || got[0] != other.Id {
			t.Errorf("ownerIds %v", got)
		}
		if fresh.GetString("updatedAt") != updatedAt {
			t.Error("touched the document's updatedAt")
		}
		if got := f.reload(t, deleted).GetStringSlice("ownerIds"); len(got) != 0 {
			t.Errorf("deleted document ownerIds %v", got)
		}
	})

	t.Run("removes the user from collection owners", func(t *testing.T) {
		f := setupProcessors(t)
		other := testutil.User(t, f.app, f.team, "other@example.com", "member")
		collection := testutil.Collection(t, f.app, f.admin, "Docs", "read_write")
		testutil.Set(t, f.app, collection, "ownerIds", []string{f.user.Id, other.Id})

		f.publish(t, "users.delete", f.user, nil)

		if got := f.reload(t, collection).GetStringSlice("ownerIds"); len(got) != 1 || got[0] != other.Id {
			t.Fatalf("ownerIds %v", got)
		}
	})
}

func TestUserUpdatedProcessor(t *testing.T) {
	t.Run("sends a security notice to the previous email", func(t *testing.T) {
		f := setupProcessors(t)
		f.publish(t, "users.update", f.user, &events.Changes{
			Attributes: map[string]any{"email": "new@example.com"},
			Previous:   map[string]any{"email": "ada@example.com"},
		})
		emails := f.queued(t, "EmailTask", "EmailUpdatedEmail")
		if len(emails) != 1 {
			t.Fatalf("%d notices queued", len(emails))
		}
		for _, want := range []string{`"to":"ada@example.com"`, `"email":"new@example.com"`, `"teamName":"Acme"`} {
			if !strings.Contains(emails[0], want) {
				t.Errorf("email %s lacks %s", emails[0], want)
			}
		}
	})

	t.Run("does not send a security notice when the email did not change", func(t *testing.T) {
		f := setupProcessors(t)
		f.publish(t, "users.update", f.user, &events.Changes{
			Attributes: map[string]any{"name": "New name"},
			Previous:   map[string]any{"name": "Ada"},
		})
		if n := len(f.queued(t, "EmailTask", "EmailUpdatedEmail")); n != 0 {
			t.Fatalf("%d notices queued", n)
		}
	})
}

func TestUserDemotedAndSuspendedProcessors(t *testing.T) {
	for _, name := range []string{"users.demote", "users.suspend"} {
		t.Run(name+" schedules the cleanup of the user's API keys and webhooks", func(t *testing.T) {
			f := setupProcessors(t)
			f.publish(t, name, f.user, nil)
			if n := len(f.queued(t, cleanup.CleanupDemotedUserTask, f.user.Id)); n != 1 {
				t.Fatalf("%d cleanups queued", n)
			}
		})
	}

	t.Run("suspending revokes the user's OAuth grants", func(t *testing.T) {
		f := setupProcessors(t)
		client := testutil.Save(t, f.app, "oauth_clients", map[string]any{
			"name": "App", "teamId": f.team.Id, "createdById": f.admin.Id, "clientId": "client", "clientType": "public",
			"redirectUris": []string{"https://example.com/callback"},
		})
		grant := testutil.Save(t, f.app, "oauth_authentications", map[string]any{
			"oauthClientId": client.Id, "userId": f.user.Id, "scope": []string{"read"},
			"accessTokenHash": "a", "refreshTokenHash": "r",
		})
		f.publish(t, "users.suspend", f.user, nil)
		if f.reload(t, grant).GetDateTime("deletedAt").IsZero() {
			t.Fatal("the grant was not revoked")
		}
	})
}
