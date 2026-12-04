package notifications_test

// Go versions of the Node tests of NotificationHelper
// .getCommentNotificationRecipients, GroupMentionedInCommentNotificationsTask
// and DocumentAccessRequestNotificationsTask, and tests of the comment and
// reaction tasks.

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// comment is buildComment: a comment by user on d, replying to parent
// unless it is nil, with data as its content, or an empty paragraph.
func (f *fixture) comment(t *testing.T, d, user, parent *core.Record, data string) *core.Record {
	t.Helper()
	if data == "" {
		data = string(content.EmptyDoc)
	}
	fields := map[string]any{"documentId": d.Id, "createdById": user.Id, "data": types.JSONRaw(data)}
	if parent != nil {
		fields["parentCommentId"] = parent.Id
	}
	return testutil.Save(t, f.app, "comments", fields)
}

// setTime sets an autodate field, which a save would overwrite.
func (f *fixture) setTime(t *testing.T, collection, id, field string, at time.Time) {
	t.Helper()
	dt, _ := types.ParseDateTime(at)
	_, err := f.app.DB().Update(collection, dbx.Params{field: dt.String()}, dbx.HashExp{"id": id}).Execute()
	if err != nil {
		t.Fatal(err)
	}
}

// membership gives user a permission on the document or collection named
// by column.
func (f *fixture) membership(t *testing.T, user *core.Record, column, id, permission string) {
	t.Helper()
	testutil.Save(t, f.app, "user_permissions", map[string]any{
		"userId": user.Id, column: id, "permission": permission, "createdById": user.Id,
	})
}

// ids returns the records' ids.
func ids(recs []*core.Record) []string {
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i] = r.Id
	}
	return out
}

// recipients returns the users notified of event about the document, in
// creation order.
func (f *fixture) recipients(t *testing.T, event, documentID string) []string {
	t.Helper()
	recs, err := f.app.FindRecordsByFilter("notifications", "event = {:e} && documentId = {:d}", "createdAt", 0, 0,
		dbx.Params{"e": event, "d": documentID})
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i] = r.GetString("userId")
	}
	return out
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// commentCreated runs CommentCreatedNotificationsTask for c and returns the
// users notified of it.
func (f *fixture) commentCreated(t *testing.T, c *core.Record) []string {
	t.Helper()
	newRunner(f).run(t, "CommentCreatedNotificationsTask", events.Event{
		Name: "comments.create", ModelID: c.Id, DocumentID: c.GetString("documentId"), ActorID: c.GetString("createdById"),
	})
	return f.recipients(t, "comments.create", c.GetString("documentId"))
}

// --- getCommentNotificationRecipients --------------------------------------

func TestCommentRecipients(t *testing.T) {
	t.Run("a new thread notifies the subscribers who want it", func(t *testing.T) {
		f := setup(t)
		enabled, disabled := f.member(t, "on@acme.test"), f.member(t, "off@acme.test")
		f.setting(t, enabled, "comments.create", true)
		f.setting(t, disabled, "comments.create", false)
		for _, u := range []*core.Record{f.actor, enabled, disabled} {
			f.subscription(t, map[string]any{"userId": u.Id, "documentId": f.document.Id})
		}
		got := f.commentCreated(t, f.comment(t, f.document, f.actor, nil, ""))
		if !slices.Equal(got, []string{enabled.Id}) {
			t.Fatalf("notified %v, want %v", got, enabled.Id)
		}
	})

	t.Run("a new thread in a draft notifies only the document's subscribers", func(t *testing.T) {
		f := setup(t)
		draft := f.doc(t, f.collection, f.actor, "Draft", map[string]any{"publishedAt": "", "outlineCollectionId": ""})
		var users []*core.Record
		for i := range 3 {
			u := f.member(t, fmt.Sprintf("draft%d@acme.test", i))
			f.membership(t, u, "documentId", draft.Id, "read")
			users = append(users, u)
		}
		f.subscription(t, map[string]any{"userId": users[0].Id, "outlineCollectionId": f.collection.Id})
		f.subscription(t, map[string]any{"userId": users[1].Id, "outlineCollectionId": f.collection.Id})
		f.subscription(t, map[string]any{"userId": users[2].Id, "documentId": draft.Id})
		got := f.commentCreated(t, f.comment(t, draft, f.actor, nil, ""))
		if !slices.Equal(got, []string{users[2].Id}) {
			t.Fatalf("notified %v, want %v", got, users[2].Id)
		}
	})

	t.Run("a reply notifies the thread, not the other subscribers", func(t *testing.T) {
		f := setup(t)
		inThread, notInThread, disabled := f.member(t, "in@acme.test"), f.member(t, "out@acme.test"), f.member(t, "off@acme.test")
		f.setting(t, disabled, "comments.create", false)
		for _, u := range []*core.Record{f.actor, inThread, notInThread, disabled} {
			f.subscription(t, map[string]any{"userId": u.Id, "documentId": f.document.Id})
		}
		parent := f.comment(t, f.document, inThread, nil, "")
		f.comment(t, f.document, disabled, parent, "")
		got := f.commentCreated(t, f.comment(t, f.document, f.actor, parent, ""))
		if !slices.Equal(got, []string{inThread.Id}) {
			t.Fatalf("notified %v, want %v", got, inThread.Id)
		}
	})

	t.Run("a reply notifies the thread without a subscription", func(t *testing.T) {
		f := setup(t)
		inThread := f.member(t, "in@acme.test")
		parent := f.comment(t, f.document, inThread, nil, "")
		got := f.commentCreated(t, f.comment(t, f.document, f.actor, parent, ""))
		if !slices.Equal(got, []string{inThread.Id}) {
			t.Fatalf("notified %v, want %v", got, inThread.Id)
		}
	})

	t.Run("users who viewed the document after the comment are left out", func(t *testing.T) {
		f := setup(t)
		before, after := f.member(t, "before@acme.test"), f.member(t, "after@acme.test")
		for _, u := range []*core.Record{before, after} {
			f.subscription(t, map[string]any{"userId": u.Id, "documentId": f.document.Id})
		}
		c := f.comment(t, f.document, f.actor, nil, "")
		created := c.GetDateTime("createdAt").Time()
		for u, at := range map[*core.Record]time.Time{before: created.Add(-time.Minute), after: created.Add(time.Minute)} {
			v := testutil.Save(t, f.app, "views", map[string]any{"userId": u.Id, "documentId": f.document.Id, "count": 1})
			f.setTime(t, "views", v.Id, "updatedAt", at)
		}
		got := f.commentCreated(t, c)
		if !slices.Equal(got, []string{before.Id}) {
			t.Fatalf("notified %v, want %v", got, before.Id)
		}
	})

	now := time.Now()
	optOut := func(f *fixture, u *core.Record, at time.Time) {
		f.subscription(t, map[string]any{"userId": u.Id, "documentId": f.document.Id, "deletedAt": types.NowDateTime().Add(at.Sub(now))})
	}

	t.Run("a reply leaves out who unsubscribed after joining the thread", func(t *testing.T) {
		f := setup(t)
		inThread := f.member(t, "in@acme.test")
		parent := f.comment(t, f.document, inThread, nil, "")
		optOut(f, inThread, now.Add(time.Minute))
		if got := f.commentCreated(t, f.comment(t, f.document, f.actor, parent, "")); len(got) != 0 {
			t.Fatalf("notified %v, want nobody", got)
		}
	})

	t.Run("a reply notifies who joined the thread again after unsubscribing", func(t *testing.T) {
		f := setup(t)
		inThread := f.member(t, "in@acme.test")
		optOut(f, inThread, now.Add(-time.Minute))
		parent := f.comment(t, f.document, inThread, nil, "")
		got := f.commentCreated(t, f.comment(t, f.document, f.actor, parent, ""))
		if !slices.Equal(got, []string{inThread.Id}) {
			t.Fatalf("notified %v, want %v", got, inThread.Id)
		}
	})

	t.Run("a reply notifies who was mentioned in the thread after unsubscribing", func(t *testing.T) {
		f := setup(t)
		inThread := f.member(t, "in@acme.test")
		parent := f.comment(t, f.document, inThread, nil, "")
		optOut(f, inThread, now.Add(time.Minute))
		m := f.notification(t, "comments.mentioned", map[string]any{"userId": inThread.Id, "commentId": parent.Id})
		f.setTime(t, "notifications", m.Id, "createdAt", now.Add(2*time.Minute))
		got := f.commentCreated(t, f.comment(t, f.document, f.actor, parent, ""))
		if !slices.Equal(got, []string{inThread.Id}) {
			t.Fatalf("notified %v, want %v", got, inThread.Id)
		}
	})
}

// --- CommentCreated, CommentUpdated and reactions ---------------------------

func TestCommentCreated(t *testing.T) {
	f := setup(t)
	f.subscription(t, map[string]any{"documentId": f.document.Id})
	r := newRunner(f)
	g := f.group(t, nil, f.member(t, "member@acme.test"))
	c := f.comment(t, f.document, f.actor, nil, mentionDoc("user", f.user.Id, f.actor.Id))
	r.run(t, "CommentCreatedNotificationsTask", events.Event{Name: "comments.create", ModelID: c.Id, DocumentID: f.document.Id, ActorID: f.actor.Id})

	t.Run("subscribes the author", func(t *testing.T) {
		if !f.subscribed(t, f.actor, dbx.HashExp{"documentId": f.document.Id, "deletedAt": ""}) {
			t.Fatal("the author is not subscribed")
		}
	})
	t.Run("notifies a mentioned subscriber once, of the mention", func(t *testing.T) {
		ns := f.notificationsFor(t, f.user)
		if len(ns) != 1 || ns[0].GetString("event") != "comments.mentioned" || ns[0].GetString("commentId") != c.Id {
			t.Fatalf("unexpected notifications %v", ns)
		}
	})
	t.Run("schedules the members of a mentioned group", func(t *testing.T) {
		c := f.comment(t, f.document, f.actor, nil, mentionDoc("group", g.Id, f.actor.Id))
		r.run(t, "CommentCreatedNotificationsTask", events.Event{Name: "comments.create", ModelID: c.Id, DocumentID: f.document.Id, ActorID: f.actor.Id})
		got := r.scheduled("GroupMentionedInCommentNotificationsTask")
		if len(got) != 1 || got[0].Data["groupId"] != g.Id || got[0].Data["actorId"] != f.actor.Id {
			t.Fatalf("scheduled %+v", got)
		}
	})
}

// TestCommentMentionsWithoutIDs checks that mentions of different types
// without an id do not hide each other, as Node parses one type at a time.
func TestCommentMentionsWithoutIDs(t *testing.T) {
	f := setup(t)
	g := f.group(t, nil, f.member(t, "member@acme.test"))
	mention := func(mentionType, modelID string) string {
		return fmt.Sprintf(`{"type":"mention","attrs":{"type":%q,"modelId":%q,"actorId":%q,"label":"Mention"}}`, mentionType, modelID, f.actor.Id)
	}
	data := `{"type":"doc","content":[{"type":"paragraph","content":[` + mention("group", g.Id) + `,` + mention("user", f.user.Id) + `]}]}`
	c := f.comment(t, f.document, f.actor, nil, data)
	r := newRunner(f)
	r.run(t, "CommentCreatedNotificationsTask", events.Event{Name: "comments.create", ModelID: c.Id, DocumentID: f.document.Id, ActorID: f.actor.Id})
	if ns := f.notificationsFor(t, f.user); len(ns) != 1 || ns[0].GetString("event") != "comments.mentioned" {
		t.Fatalf("unexpected notifications %v", ns)
	}
	if got := r.scheduled("GroupMentionedInCommentNotificationsTask"); len(got) != 1 || got[0].Data["groupId"] != g.Id {
		t.Fatalf("scheduled %+v", got)
	}
}

func TestCommentUpdated(t *testing.T) {
	t.Run("notifies only the new mentions", func(t *testing.T) {
		f := setup(t)
		c := f.comment(t, f.document, f.actor, nil, mentionDoc("user", f.user.Id, f.actor.Id))
		run := func(newIDs []any) {
			newRunner(f).run(t, "CommentUpdatedNotificationsTask", events.Event{
				Name: "comments.update", ModelID: c.Id, DocumentID: f.document.Id, ActorID: f.actor.Id,
				Data: map[string]any{"newMentionIds": newIDs},
			})
		}
		run([]any{"other"})
		if n := len(f.notificationsFor(t, f.user)); n != 0 {
			t.Fatalf("got %d notifications, want 0", n)
		}
		run([]any{"mention-" + f.user.Id})
		if ns := f.notificationsFor(t, f.user); len(ns) != 1 || ns[0].GetString("event") != "comments.mentioned" {
			t.Fatalf("unexpected notifications %v", ns)
		}
	})

	t.Run("a resolved thread notifies its authors and mentions", func(t *testing.T) {
		f := setup(t)
		mentioned := f.member(t, "mentioned@acme.test")
		parent := f.comment(t, f.document, f.user, nil, "")
		f.comment(t, f.document, f.actor, parent, mentionDoc("user", mentioned.Id, f.actor.Id))
		newRunner(f).run(t, "CommentUpdatedNotificationsTask", events.Event{
			Name: "comments.update", ModelID: parent.Id, DocumentID: f.document.Id, ActorID: f.actor.Id,
			Changes: &events.Changes{Attributes: map[string]any{"resolvedAt": "2026-12-02"}, Previous: map[string]any{"resolvedAt": nil}},
		})
		got := f.recipients(t, "comments.resolve", f.document.Id)
		if !sameSet(got, []string{f.user.Id, mentioned.Id}) {
			t.Fatalf("notified %v", got)
		}
	})
}

func TestReactions(t *testing.T) {
	f := setup(t)
	c := f.comment(t, f.document, f.user, nil, "")
	react := func(name, emoji string) {
		newRunner(f).run(t, map[string]string{
			"comments.add_reaction": "ReactionCreatedNotificationsTask", "comments.remove_reaction": "ReactionRemovedNotificationsTask",
		}[name], events.Event{Name: name, ModelID: c.Id, DocumentID: f.document.Id, ActorID: f.actor.Id, Data: map[string]any{"emoji": emoji}})
	}

	react("comments.add_reaction", "👍")
	ns := f.notificationsFor(t, f.user)
	if len(ns) != 1 || ns[0].GetString("event") != "reactions.create" {
		t.Fatalf("unexpected notifications %v", ns)
	}
	f.update(t, ns[0], map[string]any{"viewedAt": types.NowDateTime()})

	t.Run("a new reaction brings the notification back unread", func(t *testing.T) {
		react("comments.add_reaction", "🎉")
		ns := f.notificationsFor(t, f.user)
		var data map[string]any
		_ = ns[0].UnmarshalJSONField("data", &data)
		if len(ns) != 1 || !ns[0].GetDateTime("viewedAt").IsZero() || data["emoji"] != "🎉" {
			t.Fatalf("unexpected notifications %v", ns)
		}
	})
	t.Run("removing another reaction keeps it", func(t *testing.T) {
		react("comments.remove_reaction", "👍")
		if !f.notificationsFor(t, f.user)[0].GetDateTime("archivedAt").IsZero() {
			t.Fatal("archived")
		}
	})
	t.Run("removing the reaction archives it", func(t *testing.T) {
		react("comments.remove_reaction", "🎉")
		if f.notificationsFor(t, f.user)[0].GetDateTime("archivedAt").IsZero() {
			t.Fatal("not archived")
		}
	})
	t.Run("an own reaction does not notify", func(t *testing.T) {
		own := f.comment(t, f.document, f.actor, nil, "")
		newRunner(f).run(t, "ReactionCreatedNotificationsTask", events.Event{
			Name: "comments.add_reaction", ModelID: own.Id, DocumentID: f.document.Id, ActorID: f.actor.Id, Data: map[string]any{"emoji": "👍"},
		})
		if n := f.count(t, "notifications", dbx.HashExp{"commentId": own.Id}); n != 0 {
			t.Fatalf("got %d notifications", n)
		}
	})
}

// --- GroupMentionedInCommentNotificationsTask ------------------------------

func TestGroupMentionedInComment(t *testing.T) {
	run := func(f *fixture, g *core.Record, documentID string) []string {
		c := f.comment(t, f.document, f.actor, nil, "")
		newRunner(f).run(t, "GroupMentionedInCommentNotificationsTask", events.Event{
			Name: "comments.create", ModelID: c.Id, DocumentID: documentID, ActorID: f.actor.Id,
			Data: map[string]any{"groupId": g.Id, "actorId": f.actor.Id},
		})
		return f.recipients(t, "comments.group_mentioned", f.document.Id)
	}

	t.Run("notifies all group members with access", func(t *testing.T) {
		f := setup(t)
		m1, m2 := f.member(t, "m1@acme.test"), f.member(t, "m2@acme.test")
		g := f.group(t, nil, m1, m2)
		got := run(f, g, f.document.Id)
		if !sameSet(got, ids([]*core.Record{m1, m2})) {
			t.Fatalf("notified %v", got)
		}
		n := f.notificationsFor(t, m1)[0]
		if n.GetString("groupId") != g.Id || n.GetString("actorId") != f.actor.Id || n.GetString("commentId") == "" {
			t.Fatalf("unexpected notification %v", n)
		}
	})
	t.Run("does not notify the actor", func(t *testing.T) {
		f := setup(t)
		if got := run(f, f.group(t, nil, f.actor), f.document.Id); len(got) != 0 {
			t.Fatalf("notified %v", got)
		}
	})
	t.Run("does not notify when the group's mentions are disabled", func(t *testing.T) {
		f := setup(t)
		if got := run(f, f.group(t, map[string]any{"disableMentions": true}, f.user), f.document.Id); len(got) != 0 {
			t.Fatalf("notified %v", got)
		}
	})
	t.Run("does not notify users who turned it off", func(t *testing.T) {
		f := setup(t)
		f.setting(t, f.user, "comments.group_mentioned", false)
		if got := run(f, f.group(t, nil, f.user), f.document.Id); len(got) != 0 {
			t.Fatalf("notified %v", got)
		}
	})
	t.Run("notifies a large group", func(t *testing.T) {
		f := setup(t)
		var members []*core.Record
		for i := range 25 {
			members = append(members, f.member(t, fmt.Sprintf("m%d@acme.test", i)))
		}
		if got := run(f, f.group(t, nil, members...), f.document.Id); len(got) != 25 {
			t.Fatalf("notified %d users, want 25", len(got))
		}
	})
	t.Run("does not notify when the document does not exist", func(t *testing.T) {
		f := setup(t)
		if got := run(f, f.group(t, nil, f.user), "missing"); len(got) != 0 {
			t.Fatalf("notified %v", got)
		}
	})
}

// --- DocumentAccessRequestNotificationsTask --------------------------------

// accessRequest requests access to d for requester and runs the task.
func (f *fixture) accessRequest(t *testing.T, d, requester *core.Record) []string {
	t.Helper()
	req := testutil.Save(t, f.app, "access_requests", map[string]any{
		"documentId": d.Id, "userId": requester.Id, "teamId": f.team.Id, "status": "pending",
	})
	newRunner(f).run(t, "DocumentAccessRequestNotificationsTask", events.Event{
		Name: "access_requests.create", ModelID: req.Id, DocumentID: d.Id, ActorID: requester.Id,
	})
	return f.recipients(t, "access_requests.create", d.Id)
}

// bareCollection creates a collection without memberships.
func (f *fixture) bareCollection(t *testing.T, extra map[string]any) *core.Record {
	t.Helper()
	data := map[string]any{"name": "Bare", "teamId": f.team.Id, "createdById": f.actor.Id, "urlId": fmt.Sprintf("bare%06d", urlIDs)}
	urlIDs++
	maps.Copy(data, extra)
	return testutil.Save(t, f.app, "collections", data)
}

func TestDocumentAccessRequest(t *testing.T) {
	t.Run("does nothing when the document is missing", func(t *testing.T) {
		f := setup(t)
		newRunner(f).run(t, "DocumentAccessRequestNotificationsTask", events.Event{
			Name: "access_requests.create", ModelID: "ar1", DocumentID: "doc1", ActorID: f.actor.Id,
		})
	})

	t.Run("notifies the document managers", func(t *testing.T) {
		f := setup(t)
		m1, m2, requester := f.member(t, "m1@acme.test"), f.member(t, "m2@acme.test"), f.member(t, "req@acme.test")
		d := f.doc(t, f.bareCollection(t, nil), f.actor, "Doc", nil)
		f.membership(t, m1, "documentId", d.Id, "admin")
		f.membership(t, m2, "documentId", d.Id, "admin")
		got := f.accessRequest(t, d, requester)
		if !sameSet(got, ids([]*core.Record{m1, m2})) {
			t.Fatalf("notified %v", got)
		}
		n := f.notificationsFor(t, m1)[0]
		if n.GetString("actorId") != requester.Id || n.GetString("teamId") != f.team.Id || n.GetString("accessRequestId") == "" {
			t.Fatalf("unexpected notification %v", n)
		}
	})

	t.Run("notifies the collection managers", func(t *testing.T) {
		f := setup(t)
		m1, m2, requester := f.member(t, "m1@acme.test"), f.member(t, "m2@acme.test"), f.member(t, "req@acme.test")
		c := f.bareCollection(t, nil)
		f.membership(t, m1, "outlineCollectionId", c.Id, "admin")
		f.membership(t, m2, "outlineCollectionId", c.Id, "admin")
		got := f.accessRequest(t, f.doc(t, c, f.actor, "Doc", nil), requester)
		if !sameSet(got, ids([]*core.Record{m1, m2})) {
			t.Fatalf("notified %v", got)
		}
	})

	t.Run("does not notify suspended managers", func(t *testing.T) {
		f := setup(t)
		manager := f.member(t, "m@acme.test")
		f.update(t, manager, map[string]any{"suspendedAt": types.NowDateTime()})
		d := f.doc(t, f.bareCollection(t, nil), f.actor, "Doc", nil)
		f.membership(t, manager, "documentId", d.Id, "admin")
		if got := f.accessRequest(t, d, f.user); len(got) != 0 {
			t.Fatalf("notified %v", got)
		}
	})

	t.Run("does not notify managers who turned it off", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.bareCollection(t, nil), f.actor, "Doc", nil)
		f.membership(t, f.actor, "documentId", d.Id, "admin")
		f.setting(t, f.actor, "access_requests.create", false)
		if got := f.accessRequest(t, d, f.user); len(got) != 0 {
			t.Fatalf("notified %v", got)
		}
	})

	t.Run("falls back to the workspace admins", func(t *testing.T) {
		f := setup(t)
		got := f.accessRequest(t, f.doc(t, f.bareCollection(t, nil), f.actor, "Doc", nil), f.user)
		if !slices.Equal(got, []string{f.actor.Id}) {
			t.Fatalf("notified %v, want the workspace admin", got)
		}
	})

	t.Run("does not fall back when the document has admins", func(t *testing.T) {
		f := setup(t)
		manager := f.member(t, "m@acme.test")
		d := f.doc(t, f.bareCollection(t, nil), f.actor, "Doc", nil)
		f.membership(t, manager, "documentId", d.Id, "admin")
		if got := f.accessRequest(t, d, f.user); !slices.Equal(got, []string{manager.Id}) {
			t.Fatalf("notified %v, want the document admin", got)
		}
	})

	t.Run("only the owner of a personal collection is notified", func(t *testing.T) {
		f := setup(t)
		owner := f.member(t, "owner@acme.test")
		d := f.doc(t, f.bareCollection(t, map[string]any{"ownerId": owner.Id}), owner, "Doc", nil)
		if got := f.accessRequest(t, d, f.user); !slices.Equal(got, []string{owner.Id}) {
			t.Fatalf("notified %v, want the collection owner", got)
		}
	})

	t.Run("ignores a request that is not pending", func(t *testing.T) {
		f := setup(t)
		d := f.doc(t, f.bareCollection(t, nil), f.actor, "Doc", nil)
		req := testutil.Save(t, f.app, "access_requests", map[string]any{
			"documentId": d.Id, "userId": f.user.Id, "teamId": f.team.Id, "status": "approved",
		})
		newRunner(f).run(t, "DocumentAccessRequestNotificationsTask", events.Event{
			Name: "access_requests.create", ModelID: req.Id, DocumentID: d.Id, ActorID: f.user.Id,
		})
		if got := f.recipients(t, "access_requests.create", d.Id); len(got) != 0 {
			t.Fatalf("notified %v", got)
		}
	})
}

func TestDocumentAccessRequestOwners(t *testing.T) {
	request := func(t *testing.T, ownerPermission string) (admin, owner *core.Record, got []string) {
		f := setup(t)
		admin, owner = f.member(t, "admin@acme.test"), f.member(t, "owner@acme.test")
		d := f.doc(t, f.bareCollection(t, nil), f.actor, "Doc", map[string]any{"ownerIds": []string{owner.Id}})
		f.membership(t, admin, "documentId", d.Id, "admin")
		f.membership(t, owner, "documentId", d.Id, ownerPermission)
		return admin, owner, f.accessRequest(t, d, f.user)
	}

	t.Run("notifies owners who can manage the document instead of admins", func(t *testing.T) {
		_, owner, got := request(t, "read_write")
		if !slices.Equal(got, []string{owner.Id}) {
			t.Fatalf("notified %v, want the owner", got)
		}
	})
	t.Run("falls back to the document admins when owners cannot manage it", func(t *testing.T) {
		admin, _, got := request(t, "read")
		if !slices.Equal(got, []string{admin.Id}) {
			t.Fatalf("notified %v, want the admin", got)
		}
	})
	t.Run("notifies collection owners who can manage the document", func(t *testing.T) {
		f := setup(t)
		admin, owner := f.member(t, "admin@acme.test"), f.member(t, "owner@acme.test")
		c := f.bareCollection(t, map[string]any{"ownerIds": []string{owner.Id}})
		f.membership(t, owner, "outlineCollectionId", c.Id, "admin")
		d := f.doc(t, c, f.actor, "Doc", nil)
		f.membership(t, admin, "documentId", d.Id, "admin")
		if got := f.accessRequest(t, d, f.user); !slices.Equal(got, []string{owner.Id}) {
			t.Fatalf("notified %v, want the collection owner", got)
		}
	})
}
