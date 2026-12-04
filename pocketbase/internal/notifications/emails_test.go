package notifications_test

import (
	"encoding/json"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// EmailsProcessor

// emailJob is a queued EmailTask.
type emailJob struct {
	TemplateName   string         `json:"templateName"`
	NotificationID string         `json:"notificationId"`
	Props          map[string]any `json:"props"`
	delay          time.Duration
}

// emailed runs EmailsProcessor for the notification and returns the
// emails it queued.
func (f *fixture) emailed(t *testing.T, notificationID string) []emailJob {
	t.Helper()
	settings := f.app.Settings()
	if !settings.SMTP.Enabled {
		settings.SMTP.Enabled = true
		settings.SMTP.Host = "smtp.example.com"
		if err := f.app.Save(settings); err != nil {
			t.Fatal(err)
		}
		mail.Register(f.app, jobs.New(f.app, jobs.Config{}))
	}
	if _, err := f.app.DB().Delete("_jobs", dbx.HashExp{"name": "EmailTask"}).Execute(); err != nil {
		t.Fatal(err)
	}

	r := newRunner(f)
	r.x.WithAuth(auth.Config{URL: "https://outline.test"})
	r.run(t, "EmailsProcessor", events.Event{Name: "notifications.create", ModelID: notificationID})

	var rows []struct {
		Payload string         `db:"payload"`
		RunAt   types.DateTime `db:"runAt"`
	}
	if err := f.app.DB().Select("payload", "runAt").From("_jobs").Where(dbx.HashExp{"name": "EmailTask"}).All(&rows); err != nil {
		t.Fatal(err)
	}
	out := make([]emailJob, len(rows))
	for i, row := range rows {
		if err := json.Unmarshal([]byte(row.Payload), &out[i]); err != nil {
			t.Fatal(err)
		}
		out[i].delay = time.Until(row.RunAt.Time())
	}
	return out
}

func TestEmailsProcessorSchedulesTheNotificationsEmail(t *testing.T) {
	f := setup(t)
	for _, tc := range []struct {
		event, template string
		delayed         bool
	}{
		{"documents.update", "DocumentPublishedOrUpdatedEmail", false},
		{"documents.mentioned", "DocumentMentionedEmail", false},
		{"documents.group_mentioned", "GroupDocumentMentionedEmail", false},
		{"comments.create", "CommentCreatedEmail", true},
		{"comments.mentioned", "CommentMentionedEmail", true},
		{"comments.resolve", "CommentResolvedEmail", true},
		{"comments.group_mentioned", "GroupCommentMentionedEmail", true},
		{"documents.add_user", "DocumentSharedEmail", true},
		{"collections.create", "CollectionCreatedEmail", true},
		{"access_requests.create", "DocumentAccessRequestEmail", true},
	} {
		t.Run(tc.event, func(t *testing.T) {
			n := f.notification(t, tc.event, nil)
			sent := f.emailed(t, n.Id)
			if len(sent) != 1 || sent[0].TemplateName != tc.template || sent[0].NotificationID != n.Id {
				t.Fatalf("unexpected emails %+v", sent)
			}
			if delayed := sent[0].delay > 30*time.Second; delayed != tc.delayed {
				t.Fatalf("delay %s, want delayed %v", sent[0].delay, tc.delayed)
			}
			props := sent[0].Props
			if props["to"] != "user@acme.test" || props["userId"] != f.user.Id || props["teamUrl"] != "https://outline.test" {
				t.Fatalf("unexpected props %v", props)
			}
		})
	}
}

func TestEmailsProcessorPassesTheNotificationsModels(t *testing.T) {
	f := setup(t)
	group := testutil.Save(t, f.app, "groups", map[string]any{"name": "Design", "teamId": f.team.Id, "createdById": f.actor.Id})
	comment := testutil.Save(t, f.app, "comments", map[string]any{"documentId": f.document.Id, "createdById": f.actor.Id, "data": `{"type":"doc"}`})
	n := f.notification(t, "comments.group_mentioned", map[string]any{"groupId": group.Id, "commentId": comment.Id})
	props := f.emailed(t, n.Id)[0].Props
	if props["groupId"] != group.Id || props["commentId"] != comment.Id || props["documentId"] != f.document.Id || props["actorName"] != f.actor.GetString("name") {
		t.Fatalf("unexpected props %v", props)
	}

	rev := testutil.Save(t, f.app, "revisions", map[string]any{"documentId": f.document.Id, "userId": f.actor.Id})
	n = f.notification(t, "documents.update", map[string]any{"revisionId": rev.Id})
	props = f.emailed(t, n.Id)[0].Props
	if props["eventType"] != "documents.update" || props["revisionId"] != rev.Id || props["actorId"] != f.actor.Id {
		t.Fatalf("unexpected props %v", props)
	}
}

func TestEmailsProcessorExports(t *testing.T) {
	f := setup(t)
	for state, template := range map[string]string{"complete": "ExportSuccessEmail", "error": "ExportFailureEmail", "creating": ""} {
		op := testutil.Save(t, f.app, "file_operations", map[string]any{
			"type": "export", "state": state, "format": "outline-markdown", "teamId": f.team.Id, "userId": f.user.Id, "key": "k", "url": "", "size": 0,
		})
		n := f.notification(t, "emails.export_completed", map[string]any{"fileOperationId": op.Id})
		sent := f.emailed(t, n.Id)
		if template == "" {
			if len(sent) != 0 {
				t.Fatalf("%s: expected no email, got %+v", state, sent)
			}
			continue
		}
		if len(sent) != 1 || sent[0].TemplateName != template {
			t.Fatalf("%s: unexpected emails %+v", state, sent)
		}
	}
}

func TestEmailsProcessorSkipsSuspendedUsers(t *testing.T) {
	f := setup(t)
	n := f.notification(t, "documents.mentioned", nil)
	testutil.Set(t, f.app, f.user, "suspendedAt", types.NowDateTime())
	if sent := f.emailed(t, n.Id); len(sent) != 0 {
		t.Fatalf("expected no email, got %+v", sent)
	}
}
