package notifications_test

// Go versions of RevisionCreatedNotificationsTask.test.ts.

import (
	"encoding/json"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/notifications"
	"github.com/milesibastos/outline/pocketbase/internal/revisions"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// textDoc is a ProseMirror document with a paragraph of text and then the
// nodes.
func textDoc(text string, nodes ...map[string]any) string {
	content := []any{map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": text}}}}
	for _, n := range nodes {
		content = append(content, map[string]any{"type": "paragraph", "content": []any{n}})
	}
	out, _ := json.Marshal(map[string]any{"type": "doc", "content": content})
	return string(out)
}

// mentionNode is buildMention: a mention node of the type.
func mentionNode(id, mentionType, modelID, actorID string) map[string]any {
	return map[string]any{"type": "mention", "attrs": map[string]any{
		"id": id, "type": mentionType, "modelId": modelID, "actorId": actorID, "label": "Mention",
	}}
}

var revisionSeq = 0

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
	revisionSeq++
	f.setTime(t, "revisions", rev.Id, "createdAt", time.Now().Add(-time.Hour+time.Duration(revisionSeq)*time.Second))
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
		if ns := f.docNotifications(t, d, ""); len(ns) != 0 {
			t.Fatalf("expected no notification, got %v", ns)
		}
	})

	t.Run("does not notify a user emailed about the document in the last six hours", func(t *testing.T) {
		f := setup(t)
		d, rev := f.edited(t, map[string]any{"collaboratorIds": []string{f.actor.Id, f.user.Id}})
		f.notification(t, "documents.update", map[string]any{"documentId": d.Id, "emailedAt": types.NowDateTime().Add(-5 * time.Hour)})
		f.revisionCreated(t, d, rev, f.user)
		if n := len(f.docNotifications(t, d, "")); n != 1 {
			t.Fatalf("expected only the earlier notification, got %d", n)
		}

		// An email longer ago does not hold the notification back.
		f.update(t, f.docNotifications(t, d, "")[0], map[string]any{"emailedAt": types.NowDateTime().Add(-7 * time.Hour)})
		f.revisionCreated(t, d, rev, f.user)
		if n := len(f.docNotifications(t, d, "")); n != 2 {
			t.Fatalf("expected a new notification, got %d", n)
		}
	})

	t.Run("does not notify the last editor", func(t *testing.T) {
		f := setup(t)
		d, rev := f.edited(t, nil)
		f.revisionCreated(t, d, rev, f.actor)
		if ns := f.docNotifications(t, d, ""); len(ns) != 0 {
			t.Fatalf("expected no notification, got %v", ns)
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
		if ns := f.docNotifications(t, d, ""); len(ns) != 0 {
			t.Fatalf("expected no notification, got %v", ns)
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
		if ns := f.docNotifications(t, d, ""); len(ns) != 0 {
			t.Fatalf("expected no notification, got %v", ns)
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
		if ns := f.docNotifications(t, d, "documents.mentioned"); len(ns) != 0 {
			t.Fatalf("expected no notification, got %v", ns)
		}
	})

	t.Run("does not notify a group whose mentions are disabled", func(t *testing.T) {
		f := setup(t)
		g := f.group(t, map[string]any{"disableMentions": true}, f.user)
		d := mentioned(t, f, mentionNode("group-mention", "group", g.Id, f.actor.Id))
		if ns := f.docNotifications(t, d, ""); len(ns) != 0 {
			t.Fatalf("expected no notification, got %v", ns)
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

func TestEditDistanceOver(t *testing.T) {
	cases := []struct {
		a, b  string
		limit int
		want  bool
	}{
		{"", "", 5, false},
		{"Body", "Body!", 5, false},
		{"kitten", "sitting", 3, false},
		{"kitten", "sitting", 2, true},
		{"", "abcdef", 5, true},
		{"abcde", "", 5, false},
		{"Hello world", "Hxllx wxrld", 3, false},
		{"Hello world", "Hxllx wxrlx", 3, true},
		{"prefix middle suffix", "prefix MIDDLE suffix", 6, false},
		{"prefix middle suffix", "prefix MIDDLE suffix", 5, true},
		{"abcdefgh", "badcfehg", 5, false},
		{"abcdefgh", "badcfehg", 4, true},
		// An emoji is two UTF-16 code units, as in JavaScript.
		{"a", "a😀😀😀", 5, true},
	}
	for _, c := range cases {
		if got := notifications.EditDistanceOver(c.a, c.b, c.limit); got != c.want {
			t.Errorf("EditDistanceOver(%q, %q, %d) = %v, want %v", c.a, c.b, c.limit, got, c.want)
		}
	}

	// The band gives the answer of the full table.
	rng := rand.New(rand.NewPCG(1, 2))
	word := func() string {
		b := make([]byte, rng.IntN(12))
		for i := range b {
			b[i] = "abc"[rng.IntN(3)]
		}
		return string(b)
	}
	for range 5000 {
		a, b, limit := word(), word(), rng.IntN(7)
		if got, want := notifications.EditDistanceOver(a, b, limit), levenshtein(a, b) > limit; got != want {
			t.Fatalf("EditDistanceOver(%q, %q, %d) = %v, want %v", a, b, limit, got, want)
		}
	}
}

// levenshtein is the edit distance of two ASCII strings, from the full
// table.
func levenshtein(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
