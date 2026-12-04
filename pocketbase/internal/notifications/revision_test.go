package notifications_test

// Go versions of RevisionCreatedNotificationsTask.test.ts.

import (
	"context"
	"net/http"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/notifications"
	"github.com/milesibastos/outline/pocketbase/internal/revisions"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// textDoc is a ProseMirror document with a paragraph of text and then a
// paragraph holding each node.
func textDoc(text string, nodes ...map[string]any) string {
	return docOf(append([]map[string]any{{"type": "text", "text": text}}, nodes...)...)
}

// unreadable is the content stub with a sidecar that answers status when
// asked for the text of any content.
type unreadable struct {
	content.Stub
	status int
}

func (u *unreadable) ProsemirrorToPlainText(context.Context, content.Data) (string, error) {
	return "", &content.Error{Status: u.status, ID: "internal_error", Message: "Internal error"}
}

// revision is Revision.createFromDocument: it saves a revision of the
// document as it is now. Each revision is a second newer than the last.
func (f *fixture) revision(t *testing.T, d *core.Record) *core.Record {
	t.Helper()
	rev, err := revisions.BuildFromDocument(f.app, f.find(t, "documents", d.Id))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.app.Save(rev); err != nil {
		t.Fatal(err)
	}
	f.revisions++
	f.setTime(t, "revisions", rev.Id, "createdAt", time.Now().Add(-time.Hour+time.Duration(f.revisions)*time.Second))
	return rev
}

// edited is a document by f.actor with a first revision, then new content
// and a second revision, which it returns.
func (f *fixture) edited(t *testing.T, extra map[string]any) (*core.Record, *core.Record) {
	t.Helper()
	d := f.doc(t, f.collection, f.actor, "Edited", extra)
	f.revision(t, d)
	f.update(t, d, map[string]any{"content": textDoc("Updated body content")})
	return d, f.revision(t, d)
}

// revisionCreated performs RevisionCreatedNotificationsTask for the
// revision, by actor.
func (f *fixture) revisionCreated(t *testing.T, d, rev, actor *core.Record) *runner {
	t.Helper()
	r := newRunner(f)
	r.run(t, "RevisionCreatedNotificationsTask", events.Event{
		Name: "revisions.create", DocumentID: d.Id, ActorID: actor.Id, ModelID: rev.Id,
	})
	return r
}

func (f *fixture) docNotifications(t *testing.T, d *core.Record, event string) []*core.Record {
	t.Helper()
	where := dbx.HashExp{"documentId": d.Id}
	if event != "" {
		where["event"] = event
	}
	ns, err := f.app.FindAllRecords("notifications", where)
	if err != nil {
		t.Fatal(err)
	}
	return ns
}

func TestRevisionCreatedMentionAttribution(t *testing.T) {
	for _, mentionType := range []string{"user", "group"} {
		for _, scenario := range []string{"missing", "null", "preserved", "self"} {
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
				}
				d := f.doc(t, f.collection, f.actor, "Mentions", nil)
				f.revision(t, d)
				f.update(t, d, map[string]any{"content": mentionDoc(mentionType, modelID, actorID)})
				rev := f.revision(t, d)
				f.revisionCreated(t, d, rev, f.actor)

				ns := f.docNotifications(t, d, event)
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
				if len(ns) != 1 || ns[0].GetString("userId") != recipient.Id || ns[0].GetString("actorId") != want ||
					ns[0].GetString("revisionId") != rev.Id {
					t.Fatalf("unexpected notifications %v", ns)
				}
			})
		}
	}
}

func TestRevisionCreated(t *testing.T) {
	t.Run("notifies the other collaborators", func(t *testing.T) {
		f := setup(t)
		d, rev := f.edited(t, map[string]any{"collaboratorIds": []string{f.actor.Id, f.user.Id}})
		r := f.revisionCreated(t, d, rev, f.user)
		ns := f.docNotifications(t, d, "")
		if len(ns) != 1 || ns[0].GetString("userId") != f.user.Id || ns[0].GetString("event") != "documents.update" ||
			ns[0].GetString("actorId") != f.actor.Id || ns[0].GetString("revisionId") != rev.Id {
			t.Fatalf("unexpected notifications %v", ns)
		}
		if len(r.pub.events) != 1 || r.pub.events[0].Name != "notifications.create" {
			t.Fatalf("unexpected events %+v", r.pub.events)
		}
	})

	t.Run("does not notify a user who viewed the document since the update", func(t *testing.T) {
		f := setup(t)
		d, rev := f.edited(t, map[string]any{"collaboratorIds": []string{f.actor.Id, f.user.Id}})
		f.setTime(t, "documents", d.Id, "updatedAt", time.Now().Add(-time.Minute))
		testutil.Save(t, f.app, "views", map[string]any{"userId": f.user.Id, "documentId": d.Id})
		f.revisionCreated(t, d, rev, f.user)
		if n := f.count(t, "notifications", dbx.HashExp{"documentId": d.Id}); n != 0 {
			t.Fatalf("expected no notification, got %d", n)
		}
	})

	t.Run("does not notify a user emailed about the document in the last six hours", func(t *testing.T) {
		f := setup(t)
		d, rev := f.edited(t, map[string]any{"collaboratorIds": []string{f.actor.Id, f.user.Id}})
		f.notification(t, "documents.update", map[string]any{"documentId": d.Id, "emailedAt": types.NowDateTime().Add(-5 * time.Hour)})
		f.revisionCreated(t, d, rev, f.user)
		if n := f.count(t, "notifications", dbx.HashExp{"documentId": d.Id}); n != 1 {
			t.Fatalf("expected only the earlier notification, got %d", n)
		}

		// An email longer ago does not hold the notification back.
		f.update(t, f.docNotifications(t, d, "")[0], map[string]any{"emailedAt": types.NowDateTime().Add(-7 * time.Hour)})
		f.revisionCreated(t, d, rev, f.user)
		if n := f.count(t, "notifications", dbx.HashExp{"documentId": d.Id}); n != 2 {
			t.Fatalf("expected a new notification, got %d", n)
		}
	})

	t.Run("does not notify the last editor", func(t *testing.T) {
		f := setup(t)
		d, rev := f.edited(t, nil)
		f.revisionCreated(t, d, rev, f.actor)
		if n := f.count(t, "notifications", dbx.HashExp{"documentId": d.Id}); n != 0 {
			t.Fatalf("expected no notification, got %d", n)
		}
	})

	t.Run("notifies subscribers, even collaborators", func(t *testing.T) {
		f := setup(t)
		subscriber := f.member(t, "subscriber@acme.test")
		d, rev := f.edited(t, map[string]any{"collaboratorIds": []string{f.user.Id, subscriber.Id}})
		f.subscription(t, map[string]any{"userId": subscriber.Id, "documentId": d.Id})
		f.revisionCreated(t, d, rev, f.user)
		if got := f.recipients(t, "documents.update", d.Id); !sameSet(got, []string{f.user.Id, subscriber.Id}) {
			t.Fatalf("unexpected recipients %v", got)
		}
	})

	t.Run("subscribes the collaborators", func(t *testing.T) {
		f := setup(t)
		other := f.member(t, "other@acme.test")
		d, rev := f.edited(t, map[string]any{"collaboratorIds": []string{f.actor.Id, f.user.Id, other.Id}})
		f.revisionCreated(t, d, rev, f.actor)
		created := eventsNamed(t, f.app, "subscriptions.create")
		var users []string
		for _, e := range created {
			if e.GetString("documentId") != d.Id {
				t.Fatalf("unexpected event %v", e)
			}
			users = append(users, e.GetString("userId"))
		}
		if !sameSet(users, []string{f.actor.Id, f.user.Id, other.Id}) {
			t.Fatalf("subscribed %v", users)
		}

		// Each collaborator who did not make the edit is notified once.
		if got := f.recipients(t, "documents.update", d.Id); !sameSet(got, []string{f.user.Id, other.Id}) {
			t.Fatalf("unexpected recipients %v", got)
		}
	})

	t.Run("does not subscribe a collaborator who unsubscribed", func(t *testing.T) {
		f := setup(t)
		other := f.member(t, "other@acme.test")
		d, rev := f.edited(t, map[string]any{"collaboratorIds": []string{f.actor.Id, f.user.Id, other.Id}})
		f.subscription(t, map[string]any{"userId": other.Id, "documentId": d.Id, "deletedAt": types.NowDateTime()})
		f.revisionCreated(t, d, rev, f.actor)
		for _, u := range []*core.Record{f.actor, f.user} {
			if !f.subscribed(t, u, dbx.HashExp{"documentId": d.Id, "deletedAt": ""}) {
				t.Fatalf("%s is not subscribed", u.GetString("email"))
			}
		}
		if f.subscribed(t, other, dbx.HashExp{"documentId": d.Id, "deletedAt": ""}) {
			t.Fatal("expected the opt-out to stay")
		}
		if got := f.recipients(t, "documents.update", d.Id); !sameSet(got, []string{f.user.Id}) {
			t.Fatalf("unexpected recipients %v", got)
		}
	})

	t.Run("notifies subscribers who did not collaborate", func(t *testing.T) {
		f := setup(t)
		d, rev := f.edited(t, map[string]any{"collaboratorIds": []string{f.actor.Id}})
		f.subscription(t, map[string]any{"documentId": d.Id})
		f.revisionCreated(t, d, rev, f.actor)
		if got := f.recipients(t, "documents.update", d.Id); !sameSet(got, []string{f.user.Id}) {
			t.Fatalf("unexpected recipients %v", got)
		}
	})

	t.Run("does not notify subscribers outside of the workspace", func(t *testing.T) {
		f := setup(t)
		outsider := testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "outsider@other.test", "member")
		d, rev := f.edited(t, map[string]any{"collaboratorIds": []string{f.user.Id}})
		f.subscription(t, map[string]any{"userId": outsider.Id, "documentId": d.Id})
		f.revisionCreated(t, d, rev, f.user)
		if got := f.recipients(t, "documents.update", d.Id); !sameSet(got, []string{f.user.Id}) {
			t.Fatalf("unexpected recipients %v", got)
		}
	})

	t.Run("does not notify of the first revision", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.collection, f.actor, "First", map[string]any{"collaboratorIds": []string{f.actor.Id, f.user.Id}})
		f.revisionCreated(t, d, f.revision(t, d), f.user)
		if n := f.count(t, "notifications", dbx.HashExp{"documentId": d.Id}); n != 0 {
			t.Fatalf("expected no notification, got %d", n)
		}
	})

	t.Run("notifies a mention when the sidecar cannot measure the change", func(t *testing.T) {
		f := setup(t)
		other := f.member(t, "other@acme.test")
		d := f.doc(t, f.collection, f.actor, "Unreadable", map[string]any{
			"content": textDoc("Body"), "collaboratorIds": []string{f.actor.Id, f.user.Id},
		})
		f.revision(t, d)
		f.update(t, d, map[string]any{"content": textDoc("Body", mentionNode("m", "user", other.Id, f.actor.Id))})
		rev := f.revision(t, d)
		r := newRunner(f)
		r.x.WithContent(&unreadable{status: http.StatusInternalServerError})
		r.run(t, "RevisionCreatedNotificationsTask", events.Event{
			Name: "revisions.create", DocumentID: d.Id, ActorID: f.actor.Id, ModelID: rev.Id,
		})
		ns := f.docNotifications(t, d, "")
		if len(ns) != 1 || ns[0].GetString("event") != "documents.mentioned" || ns[0].GetString("userId") != other.Id {
			t.Fatalf("unexpected notifications %v", ns)
		}
	})

	t.Run("retries when the sidecar is unavailable", func(t *testing.T) {
		f := setup(t)
		other := f.member(t, "other@acme.test")
		d := f.doc(t, f.collection, f.actor, "Unavailable", map[string]any{
			"content": textDoc("Body"), "collaboratorIds": []string{f.actor.Id, f.user.Id},
		})
		f.revision(t, d)
		f.update(t, d, map[string]any{"content": textDoc("Body", mentionNode("m", "user", other.Id, f.actor.Id))})
		rev := f.revision(t, d)
		r := newRunner(f)
		r.x.WithContent(&unreadable{status: http.StatusServiceUnavailable})
		err := r.x.Run(context.Background(), f.app, "RevisionCreatedNotificationsTask", events.Event{
			Name: "revisions.create", DocumentID: d.Id, ActorID: f.actor.Id, ModelID: rev.Id, IP: ip,
		})
		if err == nil {
			t.Fatal("expected an error so the job is retried")
		}
		if ns := f.docNotifications(t, d, ""); len(ns) != 0 {
			t.Fatalf("expected no notifications before the retry, got %v", ns)
		}
	})

	t.Run("does not notify of a change under the threshold", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.collection, f.actor, "Small", map[string]any{
			"content": textDoc("Body"), "collaboratorIds": []string{f.actor.Id, f.user.Id},
		})
		f.revision(t, d)
		f.update(t, d, map[string]any{"content": textDoc("Body!")})
		f.revisionCreated(t, d, f.revision(t, d), f.actor)
		if n := f.count(t, "notifications", dbx.HashExp{"documentId": d.Id}); n != 0 {
			t.Fatalf("expected no notification, got %d", n)
		}
	})
}

func TestRevisionCreatedMentions(t *testing.T) {
	// mentioned adds a paragraph with the mention to a document by f.actor,
	// between two revisions, and performs the task.
	mentioned := func(t *testing.T, f *fixture, mention map[string]any) *core.Record {
		t.Helper()
		d := f.doc(t, f.collection, f.actor, "Mentions", map[string]any{"content": textDoc("Body")})
		f.revision(t, d)
		f.update(t, d, map[string]any{"content": textDoc("Body", mention)})
		f.revisionCreated(t, d, f.revision(t, d), f.actor)
		return d
	}

	t.Run("notifies a mention under the change threshold", func(t *testing.T) {
		f := setup(t)
		d := mentioned(t, f, mentionNode("test-mention-id", "user", f.user.Id, f.actor.Id))
		ns := f.docNotifications(t, d, "")
		if len(ns) != 1 || ns[0].GetString("event") != "documents.mentioned" || ns[0].GetString("userId") != f.user.Id ||
			ns[0].GetString("actorId") != f.actor.Id {
			t.Fatalf("unexpected notifications %v", ns)
		}
	})

	t.Run("does not notify a mention already in the revision before", func(t *testing.T) {
		f := setup(t)
		mention := mentionNode("kept", "user", f.user.Id, f.actor.Id)
		d := f.doc(t, f.collection, f.actor, "Mentions", map[string]any{"content": textDoc("Body", mention)})
		f.revision(t, d)
		f.update(t, d, map[string]any{"content": textDoc("Body changed", mention)})
		f.revisionCreated(t, d, f.revision(t, d), f.actor)
		if n := f.count(t, "notifications", dbx.HashExp{"documentId": d.Id, "event": "documents.mentioned"}); n != 0 {
			t.Fatalf("expected no notification, got %d", n)
		}
	})

	t.Run("does not notify a group whose mentions are disabled", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, map[string]any{"disableMentions": true}, f.user)
		d := mentioned(t, f, mentionNode("group-mention", "group", g.Id, f.actor.Id))
		if n := f.count(t, "notifications", dbx.HashExp{"documentId": d.Id}); n != 0 {
			t.Fatalf("expected no notification, got %d", n)
		}
	})

	t.Run("subscribes a mentioned user", func(t *testing.T) {
		f := setup(t)
		d := mentioned(t, f, mentionNode("m", "user", f.user.Id, f.actor.Id))
		if !f.subscribed(t, f.user, dbx.HashExp{"documentId": d.Id, "event": notifications.SubscriptionType, "deletedAt": ""}) {
			t.Fatal("expected a subscription")
		}
	})

	t.Run("respects a prior unsubscribe of a mentioned user", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.collection, f.actor, "Mentions", map[string]any{"content": textDoc("Body")})
		prior := f.subscription(t, map[string]any{"documentId": d.Id, "deletedAt": types.NowDateTime()})
		f.revision(t, d)
		f.update(t, d, map[string]any{"content": textDoc("Body", mentionNode("m", "user", f.user.Id, f.actor.Id))})
		f.revisionCreated(t, d, f.revision(t, d), f.actor)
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
		d := mentioned(t, f, mentionNode("g", "group", g.Id, f.actor.Id))
		if f.subscribed(t, f.user, dbx.HashExp{"documentId": d.Id}) {
			t.Fatal("expected no subscription")
		}
		ns := f.docNotifications(t, d, "")
		if len(ns) != 1 || ns[0].GetString("event") != "documents.group_mentioned" || ns[0].GetString("groupId") != g.Id {
			t.Fatalf("unexpected notifications %v", ns)
		}
	})
}
