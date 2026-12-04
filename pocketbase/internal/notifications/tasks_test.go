package notifications_test

// Go versions of the Node tests of NotificationsProcessor and of the
// notification and subscription tasks in server/queues/tasks.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/notifications"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

const ip = "127.0.0.1"

// published records the events the tasks publish.
type published struct{ events []events.Event }

func (p *published) Publish(_ core.App, e events.Event) error {
	p.events = append(p.events, e)
	return nil
}

type runner struct {
	f    *fixture
	jobs *testutil.Jobs
	pub  *published
	x    *notifications.Tasks
}

func newRunner(f *fixture) *runner {
	r := &runner{f: f, jobs: &testutil.Jobs{}, pub: &published{}}
	r.x = notifications.NewTasks(r.jobs, r.pub)
	return r
}

// run performs the processor or task with the event.
func (r *runner) run(t *testing.T, name string, ev events.Event) {
	t.Helper()
	if ev.IP == "" {
		ev.IP = ip
	}
	if ev.TeamID == "" {
		ev.TeamID = r.f.team.Id
	}
	if err := r.x.Run(context.Background(), r.f.app, name, ev); err != nil {
		t.Fatal(err)
	}
}

// scheduled returns the events the processors scheduled task with.
func (r *runner) scheduled(task string) []events.Event {
	var out []events.Event
	for _, p := range r.jobs.Named(task) {
		out = append(out, p.(events.Event))
	}
	return out
}

func (f *fixture) count(t *testing.T, collection string, where dbx.HashExp) int {
	t.Helper()
	var exprs []dbx.Expression
	if len(where) > 0 {
		exprs = append(exprs, where)
	}
	n, err := f.app.CountRecords(collection, exprs...)
	if err != nil {
		t.Fatal(err)
	}
	return int(n)
}

func (f *fixture) notificationsFor(t *testing.T, user *core.Record) []*core.Record {
	t.Helper()
	recs, err := f.app.FindRecordsByFilter("notifications", "userId = {:u}", "createdAt", 0, 0, dbx.Params{"u": user.Id})
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

// member adds a member to the workspace.
func (f *fixture) member(t *testing.T, email string) *core.Record {
	t.Helper()
	return testutil.User(t, f.app, f.team, email, "member")
}

// update saves the fields on the record.
func (f *fixture) update(t *testing.T, rec *core.Record, fields map[string]any) {
	t.Helper()
	rec.Load(fields)
	if err := f.app.Save(rec); err != nil {
		t.Fatal(err)
	}
}

// subscribed reports whether the user has a subscription matching where.
func (f *fixture) subscribed(t *testing.T, user *core.Record, where dbx.HashExp) bool {
	t.Helper()
	where["userId"] = user.Id
	return len(f.subscriptionsOf(t, where)) > 0
}

// deleted reports whether a subscription is deleted (an opt-out).
func (f *fixture) deleted(t *testing.T, sub *core.Record) bool {
	t.Helper()
	return !f.find(t, "subscriptions", sub.Id).GetDateTime("deletedAt").IsZero()
}

// setting turns a notification setting on or off.
func (f *fixture) setting(t *testing.T, user *core.Record, event string, on bool) {
	t.Helper()
	var settings map[string]any
	_ = user.UnmarshalJSONField("notificationSettings", &settings)
	if settings == nil {
		settings = map[string]any{}
	}
	settings[event] = on
	f.update(t, user, map[string]any{"notificationSettings": settings})
}

// private creates a collection only the actor can read.
func (f *fixture) private(t *testing.T) *core.Record {
	t.Helper()
	c := f.as(t, f.actor).Post("/api/collections.create", map[string]any{"name": "Private"}).Expect(t, http.StatusOK).Data()
	return f.find(t, "collections", c["id"].(string))
}

// group creates a group with the members.
func (f *fixture) group(t *testing.T, extra map[string]any, members ...*core.Record) *core.Record {
	t.Helper()
	data := map[string]any{"name": "Group", "teamId": f.team.Id, "createdById": f.actor.Id}
	maps.Copy(data, extra)
	g := testutil.Save(t, f.app, "groups", data)
	for _, m := range members {
		testutil.Save(t, f.app, "group_users", map[string]any{
			"groupId": g.Id, "userId": m.Id, "createdById": f.actor.Id, "permission": "member",
		})
	}
	return g
}

// mentionNode is buildMention: a mention node. A nil actorID leaves
// actorId out, "null" stores a null.
func mentionNode(id, mentionType, modelID string, actorID any) map[string]any {
	attrs := map[string]any{"id": id, "type": mentionType, "modelId": modelID, "label": "Mention"}
	switch actorID {
	case nil:
	case "null":
		attrs["actorId"] = nil
	default:
		attrs["actorId"] = actorID
	}
	return map[string]any{"type": "mention", "attrs": attrs}
}

// mentionDoc is a ProseMirror document with one mention.
func mentionDoc(mentionType, modelID string, actorID any) string {
	return docOf(mentionNode("mention-"+modelID, mentionType, modelID, actorID))
}

// docOf is a ProseMirror document with a paragraph holding each node.
func docOf(nodes ...map[string]any) string {
	var paragraphs []any
	for _, n := range nodes {
		paragraphs = append(paragraphs, map[string]any{"type": "paragraph", "content": []any{n}})
	}
	out, _ := json.Marshal(map[string]any{"type": "doc", "content": paragraphs})
	return string(out)
}

// --- NotificationsProcessor ------------------------------------------------

// TestRegisterTasks publishes events through a real queue: each processor
// gets the events it handles, with the payload it reads.
func TestRegisterTasks(t *testing.T) {
	f := setup(t)
	q := jobs.New(f.app, jobs.Config{})
	notifications.RegisterTasks(q, service.Deps{Content: &content.Stub{}})
	for _, ev := range []events.Event{
		{Name: "documents.publish"},
		{Name: "revisions.create"},
		{Name: "documents.add_owner"},
		{Name: "collections.remove_group"},
		{Name: "documents.update"},
	} {
		if err := q.Publish(f.app, ev); err != nil {
			t.Fatal(err)
		}
	}
	var jobNames []string
	if err := f.app.DB().Select("name").From(jobs.Collection).OrderBy("name").Column(&jobNames); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"DocumentSubscriptionProcessor", "DocumentSubscriptionProcessor", // add_owner, remove_group
		"NotificationsProcessor", "NotificationsProcessor", "NotificationsProcessor", // publish, revisions.create, add_owner
		"NotificationsRevokeProcessor", // remove_group
	}
	if fmt.Sprint(jobNames) != fmt.Sprint(want) {
		t.Fatalf("queued %v, want %v", jobNames, want)
	}
}

func TestNotificationsProcessor(t *testing.T) {
	f := setup(t)
	g := f.group(t, nil, f.user)

	cases := []struct {
		name  string
		ev    events.Event
		task  string
		count int
	}{
		{"group membership changed by another user", events.Event{Name: "groups.add_user", UserID: f.user.Id, ModelID: g.Id, ActorID: f.actor.Id}, "GroupUserNotificationsTask", 1},
		{"own group membership", events.Event{Name: "groups.remove_user", UserID: f.user.Id, ModelID: g.Id, ActorID: f.user.Id}, "GroupUserNotificationsTask", 0},
		{"new document membership", events.Event{Name: "documents.add_user", UserID: f.user.Id, ActorID: f.actor.Id, Data: map[string]any{"isNew": true}}, "DocumentAddUserNotificationsTask", 1},
		{"changed document membership", events.Event{Name: "documents.add_user", UserID: f.user.Id, ActorID: f.actor.Id, Data: map[string]any{"isNew": false}}, "DocumentAddUserNotificationsTask", 0},
		{"own document membership", events.Event{Name: "documents.add_user", UserID: f.user.Id, ActorID: f.user.Id, Data: map[string]any{"isNew": true}}, "DocumentAddUserNotificationsTask", 0},
		{"new group document membership", events.Event{Name: "documents.add_group", ActorID: f.actor.Id, Data: map[string]any{"isNew": true}}, "DocumentAddGroupNotificationsTask", 1},
		{"document owner", events.Event{Name: "documents.add_owner", UserID: f.user.Id, ActorID: f.actor.Id}, "DocumentAddOwnerNotificationsTask", 1},
		{"published", events.Event{Name: "documents.publish", ActorID: f.actor.Id}, "DocumentPublishedNotificationsTask", 1},
		{"revision created", events.Event{Name: "revisions.create", ActorID: f.actor.Id}, "RevisionCreatedNotificationsTask", 1},
		{"published by an import", events.Event{Name: "documents.publish", ActorID: f.actor.Id, Data: map[string]any{"source": "import"}}, "DocumentPublishedNotificationsTask", 0},
		{"collection created", events.Event{Name: "collections.create", ActorID: f.actor.Id, Changes: &events.Changes{Attributes: map[string]any{"name": "A"}}}, "CollectionCreatedNotificationsTask", 1},
		{"collection imported", events.Event{Name: "collections.create", ActorID: f.actor.Id, Changes: &events.Changes{Attributes: map[string]any{"apiImportId": "x"}}}, "CollectionCreatedNotificationsTask", 0},
		{"new collection membership", events.Event{Name: "collections.add_user", UserID: f.user.Id, ActorID: f.actor.Id, Data: map[string]any{"isNew": true}}, "CollectionAddUserNotificationsTask", 1},
		{"own collection ownership", events.Event{Name: "collections.add_owner", UserID: f.actor.Id, ActorID: f.actor.Id}, "CollectionAddOwnerNotificationsTask", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRunner(f)
			r.run(t, "NotificationsProcessor", c.ev)
			if got := len(r.scheduled(c.task)); got != c.count {
				t.Fatalf("scheduled %s %d times, want %d", c.task, got, c.count)
			}
		})
	}
}

func TestDocumentSubscriptionProcessor(t *testing.T) {
	f := setup(t)
	other := f.member(t, "other@acme.test")
	g := f.group(t, nil, f.user, other)

	t.Run("removing a group unsubscribes each member", func(t *testing.T) {
		r := newRunner(f)
		r.run(t, "DocumentSubscriptionProcessor", events.Event{Name: "collections.remove_group", ModelID: g.Id, CollectionID: f.collection.Id, ActorID: f.actor.Id})
		got := r.scheduled("CollectionSubscriptionRemoveUserTask")
		if len(got) != 2 || got[0].Name != "collections.remove_user" || got[0].CollectionID != f.collection.Id {
			t.Fatalf("unexpected jobs %+v", got)
		}
		r.run(t, "DocumentSubscriptionProcessor", events.Event{Name: "documents.remove_group", ModelID: g.Id, DocumentID: f.document.Id, ActorID: f.actor.Id})
		if got := r.scheduled("DocumentSubscriptionRemoveUserTask"); len(got) != 2 || got[1].Name != "documents.remove_user" {
			t.Fatalf("unexpected jobs %+v", got)
		}
	})

	t.Run("new owners are subscribed", func(t *testing.T) {
		r := newRunner(f)
		r.run(t, "DocumentSubscriptionProcessor", events.Event{Name: "documents.add_owner", UserID: f.user.Id, DocumentID: f.document.Id})
		r.run(t, "DocumentSubscriptionProcessor", events.Event{Name: "collections.add_owner", UserID: f.user.Id, CollectionID: f.collection.Id})
		if len(r.scheduled("DocumentSubscriptionAddOwnerTask")) != 1 || len(r.scheduled("CollectionSubscriptionAddOwnerTask")) != 1 {
			t.Fatal("expected one job of each")
		}
	})
}

// --- DocumentPublishedNotificationsTask ------------------------------------

func TestDocumentPublishedMentionAttribution(t *testing.T) {
	for _, mentionType := range []string{"user", "group"} {
		for _, scenario := range []string{"missing", "null", "preserved", "self", "unknown"} {
			t.Run(mentionType+" "+scenario, func(t *testing.T) {
				f := setup(t)
				original := f.member(t, "original@acme.test")
				recipient := f.user
				if scenario == "self" {
					recipient = f.actor
				}
				modelID, event := recipient.Id, "documents.mentioned"
				if mentionType == "group" {
					modelID, event = f.group(t, nil, recipient).Id, "documents.group_mentioned"
				}
				var actorID any
				switch scenario {
				case "null":
					actorID = "null"
				case "preserved":
					actorID = original.Id
				case "unknown":
					// No such user: the event's actor is used, so the
					// notification can be saved.
					actorID = "00000000-0000-4000-8000-000000000000"
				}
				d := f.doc(t, f.collection, f.actor, "Mentions", map[string]any{"content": mentionDoc(mentionType, modelID, actorID)})

				newRunner(f).run(t, "DocumentPublishedNotificationsTask", events.Event{
					Name: "documents.publish", DocumentID: d.Id, CollectionID: f.collection.Id, ActorID: f.actor.Id,
				})

				ns, err := f.app.FindAllRecords("notifications", dbx.HashExp{"documentId": d.Id, "event": event})
				if err != nil {
					t.Fatal(err)
				}
				if scenario == "self" {
					if len(ns) != 0 {
						t.Fatalf("expected no notification, got %d", len(ns))
					}
					return
				}
				want := f.actor.Id
				if scenario == "preserved" {
					want = original.Id
				}
				if len(ns) != 1 || ns[0].GetString("userId") != recipient.Id || ns[0].GetString("actorId") != want {
					t.Fatalf("unexpected notifications %v", ns)
				}
			})
		}
	}
}

func TestDocumentPublished(t *testing.T) {
	publish := func(t *testing.T, f *fixture, d *core.Record) *runner {
		t.Helper()
		r := newRunner(f)
		r.run(t, "DocumentPublishedNotificationsTask", events.Event{
			Name: "documents.publish", DocumentID: d.Id, CollectionID: d.GetString("outlineCollectionId"), ActorID: d.GetString("createdById"),
		})
		return r
	}

	t.Run("does not notify the author", func(t *testing.T) {
		f := setup(t)
		f.setting(t, f.actor, "documents.publish", true)
		publish(t, f, f.document)
		if n := f.count(t, "notifications", nil); n != 0 {
			t.Fatalf("expected no notification, got %d", n)
		}
	})

	t.Run("notifies other users of the workspace", func(t *testing.T) {
		f := setup(t)
		f.setting(t, f.user, "documents.publish", true)
		r := publish(t, f, f.document)
		ns := f.notificationsFor(t, f.user)
		if len(ns) != 1 || ns[0].GetString("event") != "documents.publish" || ns[0].GetString("actorId") != f.actor.Id {
			t.Fatalf("unexpected notifications %v", ns)
		}

		// Notification.create publishes notifications.create for the
		// email processor.
		if len(r.pub.events) != 1 || r.pub.events[0].Name != "notifications.create" || r.pub.events[0].ModelID != ns[0].Id || r.pub.events[0].UserID != f.user.Id {
			t.Fatalf("unexpected events %+v", r.pub.events)
		}
	})

	t.Run("does not notify users without access to the collection", func(t *testing.T) {
		f := setup(t)
		f.setting(t, f.user, "documents.publish", true)
		publish(t, f, f.doc(t, f.private(t), f.actor, "Secret", nil))
		if n := f.count(t, "notifications", nil); n != 0 {
			t.Fatalf("expected no notification, got %d", n)
		}
	})

	t.Run("notifies a mentioned user once", func(t *testing.T) {
		f := setup(t)
		f.setting(t, f.user, "documents.publish", true)
		d := f.doc(t, f.collection, f.actor, "Mention", map[string]any{"content": mentionDoc("user", f.user.Id, f.actor.Id)})
		publish(t, f, d)
		ns := f.notificationsFor(t, f.user)
		if len(ns) != 1 || ns[0].GetString("event") != "documents.mentioned" {
			t.Fatalf("unexpected notifications %v", ns)
		}
	})

	t.Run("does not notify a group whose mentions are disabled", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, map[string]any{"disableMentions": true}, f.user)
		d := f.doc(t, f.collection, f.actor, "Mention", map[string]any{"content": mentionDoc("group", g.Id, f.actor.Id)})
		publish(t, f, d)
		if n := f.count(t, "notifications", nil); n != 0 {
			t.Fatalf("expected no notification, got %d", n)
		}
	})

	t.Run("subscribes a mentioned user and the collaborators", func(t *testing.T) {
		f := setup(t)
		editor := f.member(t, "editor@acme.test")
		d := f.doc(t, f.collection, f.actor, "Mention", map[string]any{
			"content":         mentionDoc("user", f.user.Id, f.actor.Id),
			"collaboratorIds": []string{f.actor.Id, editor.Id},
		})
		publish(t, f, d)
		for _, u := range []*core.Record{f.user, f.actor, editor} {
			if !f.subscribed(t, u, dbx.HashExp{"documentId": d.Id, "event": "documents.update", "deletedAt": ""}) {
				t.Fatalf("%s is not subscribed", u.GetString("email"))
			}
		}

		// Each subscription is audited as created by the subscriber.
		for _, e := range eventsNamed(t, f.app, "subscriptions.create") {
			if e.GetString("actorId") != e.GetString("userId") || e.GetString("ip") != ip {
				t.Fatalf("unexpected event %v", e)
			}
		}
	})

	t.Run("respects a prior unsubscribe of a mentioned user", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.collection, f.actor, "Mention", map[string]any{"content": mentionDoc("user", f.user.Id, f.actor.Id)})
		prior := f.subscription(t, map[string]any{"documentId": d.Id, "deletedAt": types.NowDateTime()})
		publish(t, f, d)
		if f.subscribed(t, f.user, dbx.HashExp{"documentId": d.Id, "deletedAt": ""}) {
			t.Fatal("expected no active subscription")
		}
		if !f.deleted(t, prior) {
			t.Fatal("expected the subscription to stay deleted")
		}
	})

	t.Run("does not subscribe users mentioned through a group", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, nil, f.user)
		d := f.doc(t, f.collection, f.actor, "Mention", map[string]any{"content": mentionDoc("group", g.Id, f.actor.Id)})
		publish(t, f, d)
		if f.subscribed(t, f.user, dbx.HashExp{"documentId": d.Id}) {
			t.Fatal("expected no subscription")
		}
		ns := f.notificationsFor(t, f.user)
		if len(ns) != 1 || ns[0].GetString("event") != "documents.group_mentioned" || ns[0].GetString("groupId") != g.Id {
			t.Fatalf("unexpected notifications %v", ns)
		}
	})
}

// --- Membership and ownership tasks ----------------------------------------

func TestDocumentAddUser(t *testing.T) {
	perform := func(t *testing.T, owner bool, permission string) int {
		f := setup(t)
		var owners []string
		if owner {
			owners = []string{f.user.Id}
		}
		d := f.doc(t, f.private(t), f.actor, "Shared", map[string]any{"ownerIds": owners})
		m := testutil.Save(t, f.app, "user_permissions", map[string]any{
			"documentId": d.Id, "userId": f.user.Id, "createdById": f.actor.Id, "permission": permission,
		})
		newRunner(f).run(t, "DocumentAddUserNotificationsTask", events.Event{
			Name: "documents.add_user", UserID: f.user.Id, ModelID: m.Id, DocumentID: d.Id, ActorID: f.actor.Id,
			Changes: &events.Changes{Attributes: map[string]any{"permission": permission}},
		})
		ns := f.notificationsFor(t, f.user)
		if len(ns) == 1 && ns[0].GetString("membershipId") != m.Id {
			t.Fatalf("unexpected notification %v", ns[0])
		}
		return len(ns)
	}

	t.Run("notifies a user added to a document", func(t *testing.T) {
		if n := perform(t, false, "admin"); n != 1 {
			t.Fatalf("got %d notifications", n)
		}
	})
	t.Run("does not notify an owner of the document", func(t *testing.T) {
		if n := perform(t, true, "admin"); n != 0 {
			t.Fatalf("got %d notifications", n)
		}
	})

	t.Run("does not notify a user whose access is not raised", func(t *testing.T) {
		f := setup(t)
		m := testutil.Save(t, f.app, "user_permissions", map[string]any{
			"documentId": f.document.Id, "userId": f.user.Id, "createdById": f.actor.Id, "permission": "read",
		})

		// The collection already gives the user read_write.
		newRunner(f).run(t, "DocumentAddUserNotificationsTask", events.Event{
			Name: "documents.add_user", UserID: f.user.Id, ModelID: m.Id, DocumentID: f.document.Id, ActorID: f.actor.Id,
			Changes: &events.Changes{Attributes: map[string]any{"permission": "read"}},
		})
		if n := len(f.notificationsFor(t, f.user)); n != 0 {
			t.Fatalf("got %d notifications", n)
		}
	})
}

func TestDocumentAddGroup(t *testing.T) {
	f := setup(t)
	other := f.member(t, "other@acme.test")
	g := f.group(t, nil, f.user, other, f.actor)
	r := newRunner(f)
	r.run(t, "DocumentAddGroupNotificationsTask", events.Event{
		Name: "documents.add_group", ModelID: g.Id, DocumentID: f.document.Id, ActorID: f.actor.Id,
		Data: map[string]any{"membershipId": "membership", "isNew": true},
	})
	got := r.scheduled("DocumentAddUserNotificationsTask")
	if len(got) != 2 {
		t.Fatalf("expected a job for each member but the actor, got %+v", got)
	}
	for _, e := range got {
		if e.Name != "documents.add_user" || e.ModelID != "membership" || e.UserID == f.actor.Id {
			t.Fatalf("unexpected job %+v", e)
		}
	}
}

func TestDocumentAddOwner(t *testing.T) {
	cases := []struct {
		name     string
		owner    bool
		private  bool
		optedOut bool
		want     int
	}{
		{"notifies a new owner", true, false, false, 1},
		{"does not notify a user who is no longer an owner", false, false, false, 0},
		{"does not notify an owner who cannot read the document", true, true, false, 0},
		{"does not notify an owner who unsubscribed", true, false, true, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := setup(t)
			if c.optedOut {
				f.setting(t, f.user, "documents.add_owner", false)
			}
			collection := f.collection
			if c.private {
				collection = f.private(t)
			}
			var owners []string
			if c.owner {
				owners = []string{f.user.Id}
			}
			d := f.doc(t, collection, f.actor, "Owned", map[string]any{"ownerIds": owners})
			newRunner(f).run(t, "DocumentAddOwnerNotificationsTask", events.Event{
				Name: "documents.add_owner", UserID: f.user.Id, ModelID: d.Id, DocumentID: d.Id, ActorID: f.actor.Id,
			})
			ns := f.notificationsFor(t, f.user)
			if len(ns) != c.want {
				t.Fatalf("got %d notifications, want %d", len(ns), c.want)
			}
			if c.want == 1 && (ns[0].GetString("event") != "documents.add_owner" || ns[0].GetString("documentId") != d.Id || ns[0].GetString("actorId") != f.actor.Id) {
				t.Fatalf("unexpected notification %v", ns[0])
			}
		})
	}
}

func TestCollectionAddUser(t *testing.T) {
	for _, owner := range []bool{false, true} {
		t.Run(fmt.Sprintf("owner %v", owner), func(t *testing.T) {
			f := setup(t)
			if owner {
				f.update(t, f.collection, map[string]any{"ownerIds": []string{f.user.Id}})
			}
			newRunner(f).run(t, "CollectionAddUserNotificationsTask", events.Event{
				Name: "collections.add_user", UserID: f.user.Id, CollectionID: f.collection.Id, ActorID: f.actor.Id,
			})
			want := 1
			if owner {
				// Owners receive a notification for being made an owner instead.
				want = 0
			}
			if n := f.count(t, "notifications", dbx.HashExp{"userId": f.user.Id, "event": "collections.add_user"}); n != want {
				t.Fatalf("got %d notifications, want %d", n, want)
			}
		})
	}
}

func TestCollectionAddOwner(t *testing.T) {
	for _, owner := range []bool{true, false} {
		t.Run(fmt.Sprintf("owner %v", owner), func(t *testing.T) {
			f := setup(t)
			if owner {
				f.update(t, f.collection, map[string]any{"ownerIds": []string{f.user.Id}})
			}
			newRunner(f).run(t, "CollectionAddOwnerNotificationsTask", events.Event{
				Name: "collections.add_owner", UserID: f.user.Id, ModelID: f.collection.Id, CollectionID: f.collection.Id, ActorID: f.user.Id,
			})
			ns := f.notificationsFor(t, f.user)
			if owner != (len(ns) == 1) || (owner && ns[0].GetString("outlineCollectionId") != f.collection.Id) {
				t.Fatalf("unexpected notifications %v", ns)
			}
		})
	}
}

func TestCollectionCreated(t *testing.T) {
	f := setup(t)
	f.setting(t, f.user, "collections.create", true)
	optedOut := f.member(t, "quiet@acme.test")
	suspended := f.member(t, "suspended@acme.test")
	f.update(t, suspended, map[string]any{"suspendedAt": types.NowDateTime()})
	f.setting(t, suspended, "collections.create", true)
	r := newRunner(f)

	r.run(t, "CollectionCreatedNotificationsTask", events.Event{Name: "collections.create", CollectionID: f.private(t).Id, ActorID: f.actor.Id})
	if n := f.count(t, "notifications", nil); n != 0 {
		t.Fatalf("a private collection notified %d users", n)
	}

	r.run(t, "CollectionCreatedNotificationsTask", events.Event{Name: "collections.create", CollectionID: f.collection.Id, ActorID: f.actor.Id})
	ns := f.notificationsFor(t, f.user)
	if len(ns) != 1 || ns[0].GetString("outlineCollectionId") != f.collection.Id || ns[0].GetString("actorId") != f.actor.Id {
		t.Fatalf("unexpected notifications %v", ns)
	}
	if len(f.notificationsFor(t, optedOut)) != 0 || len(f.notificationsFor(t, suspended)) != 0 {
		t.Fatal("expected no notification for users who did not opt in or are suspended")
	}
}

// --- GroupUserNotificationsTask --------------------------------------------

func TestGroupUser(t *testing.T) {
	membership := func(f *fixture, g *core.Record, name string) events.Event {
		return events.Event{Name: name, UserID: f.user.Id, ModelID: g.Id, ActorID: f.actor.Id}
	}
	eventsOf := func(ns []*core.Record) []string {
		out := make([]string, len(ns))
		for i, n := range ns {
			out[i] = n.GetString("event")
		}
		return out
	}

	for _, name := range []string{"groups.add_user", "groups.remove_user"} {
		t.Run("notifies "+name, func(t *testing.T) {
			f := setup(t)
			g := f.group(t, nil)
			newRunner(f).run(t, "GroupUserNotificationsTask", membership(f, g, name))
			ns := f.notificationsFor(t, f.user)
			if len(ns) != 1 || ns[0].GetString("event") != name || ns[0].GetString("groupId") != g.Id || ns[0].GetString("actorId") != f.actor.Id {
				t.Fatalf("unexpected notifications %v", ns)
			}
		})
	}

	t.Run("deletes an unread removal when the user is added back", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, nil)
		r := newRunner(f)
		r.run(t, "GroupUserNotificationsTask", membership(f, g, "groups.remove_user"))
		removal := f.notificationsFor(t, f.user)[0]
		r.run(t, "GroupUserNotificationsTask", membership(f, g, "groups.add_user"))
		if got := eventsOf(f.notificationsFor(t, f.user)); len(got) != 1 || got[0] != "groups.add_user" {
			t.Fatalf("unexpected notifications %v", got)
		}
		deleted := eventsNamed(t, f.app, "notifications.delete")
		if len(deleted) != 1 || deleted[0].GetString("modelId") != removal.Id || deleted[0].GetString("userId") != f.user.Id || deleted[0].GetString("actorId") != f.actor.Id {
			t.Fatalf("unexpected events %v", deleted)
		}
	})

	t.Run("deletes an unread addition when the user is removed", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, nil)
		r := newRunner(f)
		r.run(t, "GroupUserNotificationsTask", membership(f, g, "groups.add_user"))
		r.run(t, "GroupUserNotificationsTask", membership(f, g, "groups.remove_user"))
		if got := eventsOf(f.notificationsFor(t, f.user)); len(got) != 1 || got[0] != "groups.remove_user" {
			t.Fatalf("unexpected notifications %v", got)
		}
	})

	t.Run("keeps a read notification", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, nil)
		r := newRunner(f)
		r.run(t, "GroupUserNotificationsTask", membership(f, g, "groups.add_user"))
		n := f.notificationsFor(t, f.user)[0]
		f.update(t, n, map[string]any{"viewedAt": types.NowDateTime()})
		r.run(t, "GroupUserNotificationsTask", membership(f, g, "groups.remove_user"))
		if got := len(f.notificationsFor(t, f.user)); got != 2 {
			t.Fatalf("got %d notifications, want 2", got)
		}
	})

	skipped := []struct {
		name  string
		event string
		group map[string]any
		user  func(t *testing.T, f *fixture)
	}{
		{"externally managed group", "groups.add_user", map[string]any{"externalId": "ext-1"}, nil},
		{"removed user who unsubscribed", "groups.remove_user", nil, func(t *testing.T, f *fixture) { f.setting(t, f.user, "groups.add_user", false) }},
		{"user who unsubscribed", "groups.add_user", nil, func(t *testing.T, f *fixture) { f.setting(t, f.user, "groups.add_user", false) }},
		{"suspended user", "groups.remove_user", nil, func(t *testing.T, f *fixture) {
			f.update(t, f.user, map[string]any{"suspendedAt": types.NowDateTime()})
		}},
	}
	for _, c := range skipped {
		t.Run("does not notify a "+c.name, func(t *testing.T) {
			f := setup(t)
			if c.user != nil {
				c.user(t, f)
			}
			g := f.group(t, c.group)
			newRunner(f).run(t, "GroupUserNotificationsTask", membership(f, g, c.event))
			if n := len(f.notificationsFor(t, f.user)); n != 0 {
				t.Fatalf("got %d notifications", n)
			}
		})
	}
}

// --- Subscription tasks ----------------------------------------------------

func TestDocumentSubscriptionAddOwner(t *testing.T) {
	addOwner := func(t *testing.T, f *fixture, d *core.Record) {
		newRunner(f).run(t, "DocumentSubscriptionAddOwnerTask", events.Event{
			Name: "documents.add_owner", UserID: f.user.Id, ModelID: d.Id, DocumentID: d.Id, ActorID: f.user.Id,
		})
	}

	t.Run("subscribes an owner", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.collection, f.actor, "Owned", map[string]any{"ownerIds": []string{f.user.Id}})
		addOwner(t, f, d)
		if !f.subscribed(t, f.user, dbx.HashExp{"documentId": d.Id, "deletedAt": ""}) {
			t.Fatal("expected a subscription")
		}
	})

	t.Run("respects a previous unsubscribe", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.collection, f.actor, "Owned", map[string]any{"ownerIds": []string{f.user.Id}})
		prior := f.subscription(t, map[string]any{"documentId": d.Id, "deletedAt": types.NowDateTime()})
		addOwner(t, f, d)
		if !f.deleted(t, prior) {
			t.Fatal("expected the subscription to stay deleted")
		}
	})

	t.Run("does not subscribe an owner who cannot read the document", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.private(t), f.actor, "Owned", map[string]any{"ownerIds": []string{f.user.Id}})
		addOwner(t, f, d)
		if n := f.count(t, "subscriptions", dbx.HashExp{"userId": f.user.Id}); n != 0 {
			t.Fatalf("got %d subscriptions", n)
		}
	})
}

func TestCollectionSubscriptionAddOwner(t *testing.T) {
	addOwner := func(t *testing.T, f *fixture) {
		newRunner(f).run(t, "CollectionSubscriptionAddOwnerTask", events.Event{
			Name: "collections.add_owner", UserID: f.user.Id, ModelID: f.collection.Id, CollectionID: f.collection.Id, ActorID: f.user.Id,
		})
	}

	t.Run("subscribes an owner", func(t *testing.T) {
		f := setup(t)
		f.update(t, f.collection, map[string]any{"ownerIds": []string{f.user.Id}})
		addOwner(t, f)
		if !f.subscribed(t, f.user, dbx.HashExp{"outlineCollectionId": f.collection.Id, "deletedAt": ""}) {
			t.Fatal("expected a subscription")
		}
	})

	t.Run("respects a previous unsubscribe", func(t *testing.T) {
		f := setup(t)
		f.update(t, f.collection, map[string]any{"ownerIds": []string{f.user.Id}})
		prior := f.subscription(t, map[string]any{"outlineCollectionId": f.collection.Id, "deletedAt": types.NowDateTime()})
		addOwner(t, f)
		if !f.deleted(t, prior) {
			t.Fatal("expected the subscription to stay deleted")
		}
	})
}

func TestSubscriptionRemoveUser(t *testing.T) {
	t.Run("unsubscribes a user who lost access", func(t *testing.T) {
		f := setup(t)
		c := f.private(t)
		d := f.doc(t, c, f.actor, "Secret", nil)
		docSub := f.subscription(t, map[string]any{"documentId": d.Id})
		collectionSub := f.subscription(t, map[string]any{"outlineCollectionId": c.Id})
		r := newRunner(f)
		r.run(t, "DocumentSubscriptionRemoveUserTask", events.Event{Name: "documents.remove_user", UserID: f.user.Id, DocumentID: d.Id, ActorID: f.actor.Id})
		r.run(t, "CollectionSubscriptionRemoveUserTask", events.Event{Name: "collections.remove_user", UserID: f.user.Id, CollectionID: c.Id, ActorID: f.actor.Id})
		for _, s := range []*core.Record{docSub, collectionSub} {
			if !f.deleted(t, s) {
				t.Fatalf("subscription %s is still live", s.Id)
			}
		}

		// Audited as the user, whose subscription it is.
		deleted := eventsNamed(t, f.app, "subscriptions.delete")
		if len(deleted) != 2 || deleted[0].GetString("actorId") != f.user.Id {
			t.Fatalf("unexpected events %v", deleted)
		}
	})

	t.Run("keeps the subscription of a user who can still read", func(t *testing.T) {
		f := setup(t)
		docSub := f.subscription(t, map[string]any{"documentId": f.document.Id})
		collectionSub := f.subscription(t, map[string]any{"outlineCollectionId": f.collection.Id})
		r := newRunner(f)
		r.run(t, "DocumentSubscriptionRemoveUserTask", events.Event{Name: "documents.remove_user", UserID: f.user.Id, DocumentID: f.document.Id})
		r.run(t, "CollectionSubscriptionRemoveUserTask", events.Event{Name: "collections.remove_user", UserID: f.user.Id, CollectionID: f.collection.Id})
		for _, s := range []*core.Record{docSub, collectionSub} {
			if f.deleted(t, s) {
				t.Fatalf("subscription %s was deleted", s.Id)
			}
		}
	})
}
