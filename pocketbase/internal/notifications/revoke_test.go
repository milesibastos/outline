package notifications_test

// Go versions of the Node tests of NotificationsRevokeProcessor and
// RevokeUserNotificationsTask.

import (
	"context"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/notifications"
)

// --- RevokeUserNotificationsTask ---------------------------------------------

// notified creates a notification for f.user about the document or, when d
// is nil, about the collection c alone.
func (f *fixture) notified(t *testing.T, c, d *core.Record) *core.Record {
	t.Helper()
	extra := map[string]any{"outlineCollectionId": c.Id, "documentId": ""}
	event := "collections.add_user"
	if d != nil {
		extra["documentId"], event = d.Id, "documents.publish"
	}
	return f.notification(t, event, extra)
}

// exists reports whether the notification is still stored.
func (f *fixture) exists(t *testing.T, n *core.Record) bool {
	t.Helper()
	_, err := f.app.FindRecordById("notifications", n.Id)
	return err == nil
}

// revoke runs RevokeUserNotificationsTask for f.user in scope.
func (r *runner) revoke(t *testing.T, scope notifications.RevokeScope) {
	t.Helper()
	scope.UserID = r.f.user.Id
	if err := r.x.Revoke(context.Background(), r.f.app, scope); err != nil {
		t.Fatal(err)
	}
}

func TestRevokeUserNotifications(t *testing.T) {
	t.Run("revokes notifications for a collection the user can no longer read", func(t *testing.T) {
		f := setup(t)
		c := f.bareCollection(t, nil)
		n := f.notified(t, c, f.doc(t, c, f.actor, "Private", nil))
		r := newRunner(f)
		r.revoke(t, notifications.RevokeScope{CollectionID: c.Id})
		if f.exists(t, n) {
			t.Fatal("not revoked")
		}
		if len(r.pub.events) != 1 || r.pub.events[0].Name != "notifications.delete" || r.pub.events[0].ModelID != n.Id || r.pub.events[0].UserID != f.user.Id {
			t.Fatalf("published %+v", r.pub.events)
		}
	})

	t.Run("revokes notifications across delete batches", func(t *testing.T) {
		f := setup(t)
		c := f.bareCollection(t, nil)
		d := f.doc(t, c, f.actor, "Private", nil)
		var ns []*core.Record
		for range 101 {
			ns = append(ns, f.notified(t, c, d))
		}
		r := newRunner(f)
		r.revoke(t, notifications.RevokeScope{})
		for _, n := range ns {
			if f.exists(t, n) {
				t.Fatal("not revoked")
			}
		}
		if len(r.pub.events) != len(ns) {
			t.Fatalf("published %d events, want %d", len(r.pub.events), len(ns))
		}
	})

	t.Run("keeps notifications when the user can still read the document", func(t *testing.T) {
		f := setup(t)
		c := f.bareCollection(t, map[string]any{"permission": "read"})
		n := f.notified(t, c, f.doc(t, c, f.actor, "Open", nil))
		newRunner(f).revoke(t, notifications.RevokeScope{CollectionID: c.Id})
		if !f.exists(t, n) {
			t.Fatal("revoked")
		}
	})

	t.Run("keeps notifications when the user still has a document membership", func(t *testing.T) {
		f := setup(t)
		c := f.bareCollection(t, nil)
		d := f.doc(t, c, f.actor, "Shared", nil)
		f.membership(t, f.user, "documentId", d.Id, "read")
		n := f.notified(t, c, d)
		newRunner(f).revoke(t, notifications.RevokeScope{CollectionID: c.Id})
		if !f.exists(t, n) {
			t.Fatal("revoked")
		}
	})

	t.Run("revokes notifications for nested documents when scoped to a document", func(t *testing.T) {
		f := setup(t)
		c := f.bareCollection(t, nil)
		parent := f.doc(t, c, f.actor, "Parent", nil)
		child := f.doc(t, c, f.actor, "Child", map[string]any{"parentDocumentId": parent.Id})
		n := f.notified(t, c, child)
		outside := f.notified(t, c, f.doc(t, c, f.actor, "Sibling", nil))
		newRunner(f).revoke(t, notifications.RevokeScope{DocumentID: parent.Id})
		if f.exists(t, n) {
			t.Fatal("not revoked")
		}
		if !f.exists(t, outside) {
			t.Fatal("revoked a notification outside of the document")
		}
	})

	t.Run("revokes notifications for a draft the user can no longer read", func(t *testing.T) {
		f := setup(t)
		c := f.bareCollection(t, nil)
		n := f.notified(t, c, f.doc(t, c, f.actor, "Draft", map[string]any{"publishedAt": ""}))
		newRunner(f).revoke(t, notifications.RevokeScope{CollectionID: c.Id})
		if f.exists(t, n) {
			t.Fatal("not revoked")
		}
	})

	t.Run("revokes notifications for a draft when scoped to the document", func(t *testing.T) {
		f := setup(t)
		c := f.bareCollection(t, nil)
		d := f.doc(t, c, f.actor, "Draft", map[string]any{"publishedAt": ""})
		n := f.notified(t, c, d)
		newRunner(f).revoke(t, notifications.RevokeScope{DocumentID: d.Id})
		if f.exists(t, n) {
			t.Fatal("not revoked")
		}
	})

	t.Run("revokes notifications about the collection itself", func(t *testing.T) {
		f := setup(t)
		c := f.bareCollection(t, nil)
		n := f.notified(t, c, nil)
		newRunner(f).revoke(t, notifications.RevokeScope{CollectionID: c.Id})
		if f.exists(t, n) {
			t.Fatal("not revoked")
		}
	})

	t.Run("checks every notification without a scope", func(t *testing.T) {
		f := setup(t)
		private := f.bareCollection(t, nil)
		open := f.bareCollection(t, map[string]any{"permission": "read"})
		revoked := f.notified(t, private, f.doc(t, private, f.actor, "Private", nil))
		kept := f.notified(t, open, f.doc(t, open, f.actor, "Open", nil))
		about := f.notified(t, private, nil)
		newRunner(f).revoke(t, notifications.RevokeScope{})
		if f.exists(t, revoked) || !f.exists(t, kept) || f.exists(t, about) {
			t.Fatal("unexpected notifications left")
		}
	})

	t.Run("keeps notifications outside of the collection", func(t *testing.T) {
		f := setup(t)
		c, other := f.bareCollection(t, nil), f.bareCollection(t, nil)
		n := f.notified(t, other, f.doc(t, other, f.actor, "Other", nil))
		newRunner(f).revoke(t, notifications.RevokeScope{CollectionID: c.Id})
		if !f.exists(t, n) {
			t.Fatal("revoked")
		}
	})
}

// --- NotificationsRevokeProcessor ----------------------------------------------

// revokeScopes returns the scopes RevokeUserNotificationsTask was scheduled
// with.
func (r *runner) revokeScopes() []notifications.RevokeScope {
	var out []notifications.RevokeScope
	for _, p := range r.jobs.Named("RevokeUserNotificationsTask") {
		out = append(out, p.(notifications.RevokeScope))
	}
	return out
}

func expectScopes(t *testing.T, got []notifications.RevokeScope, want ...notifications.RevokeScope) {
	t.Helper()
	sortScopes := func(s []notifications.RevokeScope) {
		slices.SortStableFunc(s, func(a, b notifications.RevokeScope) int { return strings.Compare(a.UserID, b.UserID) })
	}
	sortScopes(got)
	sortScopes(want)
	if !slices.Equal(got, want) {
		t.Fatalf("scheduled %+v, want %+v", got, want)
	}
}

func TestNotificationsRevokeProcessor(t *testing.T) {
	process := func(f *fixture, ev events.Event) *runner {
		r := newRunner(f)
		if ev.ActorID == "" {
			ev.ActorID = f.actor.Id
		}
		r.run(t, "NotificationsRevokeProcessor", ev)
		return r
	}

	t.Run("checks a removed user", func(t *testing.T) {
		f := setup(t)
		r := process(f, events.Event{Name: "collections.remove_user", UserID: f.user.Id, ModelID: f.collection.Id, CollectionID: f.collection.Id})
		expectScopes(t, r.revokeScopes(), notifications.RevokeScope{UserID: f.user.Id, CollectionID: f.collection.Id})
		r = process(f, events.Event{Name: "documents.remove_user", UserID: f.user.Id, DocumentID: f.document.Id})
		expectScopes(t, r.revokeScopes(), notifications.RevokeScope{UserID: f.user.Id, DocumentID: f.document.Id})
	})

	t.Run("checks every member of a removed group", func(t *testing.T) {
		f := setup(t)
		other := f.member(t, "other@acme.test")
		g := f.group(t, nil, f.user, other)
		r := process(f, events.Event{Name: "documents.remove_group", ModelID: g.Id, DocumentID: f.document.Id})
		expectScopes(t, r.revokeScopes(),
			notifications.RevokeScope{UserID: f.user.Id, DocumentID: f.document.Id},
			notifications.RevokeScope{UserID: other.Id, DocumentID: f.document.Id})
		r = process(f, events.Event{Name: "collections.remove_group", ModelID: g.Id, CollectionID: f.collection.Id})
		expectScopes(t, r.revokeScopes(),
			notifications.RevokeScope{UserID: f.user.Id, CollectionID: f.collection.Id},
			notifications.RevokeScope{UserID: other.Id, CollectionID: f.collection.Id})
	})

	t.Run("checks a user and scope once while a check is pending", func(t *testing.T) {
		f := setup(t)
		r := newRunner(f)
		ev := events.Event{Name: "collections.remove_user", UserID: f.user.Id, CollectionID: f.collection.Id, ActorID: f.actor.Id}
		r.run(t, "NotificationsRevokeProcessor", ev)
		r.run(t, "NotificationsRevokeProcessor", ev)
		r.run(t, "NotificationsRevokeProcessor", events.Event{Name: "users.demote", UserID: f.user.Id, ActorID: f.actor.Id})
		expectScopes(t, r.revokeScopes(),
			notifications.RevokeScope{UserID: f.user.Id, CollectionID: f.collection.Id},
			notifications.RevokeScope{UserID: f.user.Id})
	})

	for _, name := range []string{"groups.remove_user", "users.demote"} {
		t.Run("checks all of the user's notifications on "+name, func(t *testing.T) {
			f := setup(t)
			r := process(f, events.Event{Name: name, UserID: f.user.Id})
			expectScopes(t, r.revokeScopes(), notifications.RevokeScope{UserID: f.user.Id})
		})
	}

	t.Run("checks all notifications of every member of a deleted group", func(t *testing.T) {
		f := setup(t)
		other := f.member(t, "other@acme.test")
		g := f.group(t, nil, f.user, other)
		r := process(f, events.Event{Name: "groups.delete", ModelID: g.Id})
		expectScopes(t, r.revokeScopes(), notifications.RevokeScope{UserID: f.user.Id}, notifications.RevokeScope{UserID: other.Id})
	})

	t.Run("checks every notified user when a collection becomes private", func(t *testing.T) {
		f := setup(t)
		other := f.member(t, "other@acme.test")
		f.notified(t, f.collection, f.document)
		f.notification(t, "collections.add_user", map[string]any{"userId": other.Id, "documentId": ""})
		r := process(f, events.Event{Name: "collections.permission_changed", CollectionID: f.collection.Id})
		expectScopes(t, r.revokeScopes(),
			notifications.RevokeScope{UserID: f.user.Id, CollectionID: f.collection.Id},
			notifications.RevokeScope{UserID: other.Id, CollectionID: f.collection.Id})
	})

	t.Run("checks every recipient when a document is moved", func(t *testing.T) {
		f := setup(t)
		other := f.member(t, "other@acme.test")
		f.notified(t, f.collection, f.document)
		f.notification(t, "documents.publish", map[string]any{"userId": other.Id})
		r := process(f, events.Event{Name: "documents.move", DocumentID: f.document.Id, CollectionID: f.collection.Id,
			Data: map[string]any{"collectionIds": []any{f.collection.Id}, "documentIds": []any{f.document.Id}}})
		expectScopes(t, r.revokeScopes(),
			notifications.RevokeScope{UserID: f.user.Id, DocumentID: f.document.Id},
			notifications.RevokeScope{UserID: other.Id, DocumentID: f.document.Id})
	})

	for _, name := range []string{"documents.restore", "documents.unarchive"} {
		t.Run("checks recipients of the document and its children on "+name, func(t *testing.T) {
			f := setup(t)
			other := f.member(t, "other@acme.test")
			child := f.doc(t, f.collection, f.actor, "Child", map[string]any{"parentDocumentId": f.document.Id})
			f.notified(t, f.collection, f.document)
			f.notification(t, "documents.publish", map[string]any{"userId": other.Id, "documentId": child.Id})
			r := process(f, events.Event{Name: name, DocumentID: f.document.Id, CollectionID: f.collection.Id})
			expectScopes(t, r.revokeScopes(),
				notifications.RevokeScope{UserID: f.user.Id, DocumentID: f.document.Id},
				notifications.RevokeScope{UserID: other.Id, DocumentID: f.document.Id})
		})
	}
}
