package slack

// Covers plugins/slack/server/processors/SlackProcessor.ts, which has no
// Node tests.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
)

const webhookURL = "https://hooks.slack.com/services/T/B/x"

func (f *fixture) postIntegration(t *testing.T, collection *core.Record, eventNames ...string) *core.Record {
	t.Helper()
	return f.integration(t, f.user, "post", "post-token", map[string]any{
		"outlineCollectionId": collection.Id, "events": eventNames,
		"settings": map[string]any{"url": webhookURL, "channel": "#general", "channelId": "C1"},
	})
}

// posted decodes the messages posted to the webhook.
func (f *fixture) posted(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, r := range f.slack.sent(webhookURL) {
		var m map[string]any
		if err := json.Unmarshal([]byte(r.body), &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func (f *fixture) process(t *testing.T, ev events.Event) {
	t.Helper()
	ev.TeamID = f.team.Id
	if err := f.p.process(context.Background(), f.app, ev); err != nil {
		t.Fatal(err)
	}
}

func TestProcessorPostsPublishedDocument(t *testing.T) {
	f := setup(t)
	f.postIntegration(t, f.open, "documents.publish", "documents.update")
	doc := f.doc(t, f.user, "Launch plan", nil)

	f.process(t, events.Event{Name: "documents.publish", DocumentID: doc.Id})
	msgs := f.posted(t)
	if len(msgs) != 1 || msgs[0]["text"] != f.user.GetString("name")+` published "Launch plan"` {
		t.Fatalf("unexpected messages %v", msgs)
	}
	a := msgs[0]["attachments"].([]any)[0].(map[string]any)
	if a["title"] != "Launch plan" || a["title_link"] != baseURL+docURL(doc) || a["text"] != "Second line" || a["footer"] != "Engineering" {
		t.Fatalf("unexpected attachment %v", a)
	}
}

func TestProcessorSkips(t *testing.T) {
	f := setup(t)
	f.postIntegration(t, f.open, "documents.publish")
	other := f.collection(t, "Other", map[string]any{"permission": "read_write"})
	f.postIntegration(t, other, "documents.update")

	draft := f.doc(t, f.user, "Draft", map[string]any{"publishedAt": ""})
	doc := f.doc(t, f.user, "Doc", nil)
	f.process(t, events.Event{Name: "documents.publish", DocumentID: doc.Id, Data: map[string]any{"source": "import"}})
	f.process(t, events.Event{Name: "documents.publish", DocumentID: draft.Id})

	// Updates are not subscribed in this collection.
	old := f.doc(t, f.user, "Old", map[string]any{"publishedAt": types.NowDateTime().Add(-time.Hour)})
	f.process(t, events.Event{Name: "revisions.create", DocumentID: old.Id})
	if msgs := f.posted(t); len(msgs) != 0 {
		t.Fatalf("expected nothing posted, got %v", msgs)
	}
}

func TestProcessorSkipsDocumentWithoutCollection(t *testing.T) {
	f := setup(t)
	f.postIntegration(t, f.open, "documents.publish", "documents.update")
	doc := f.doc(t, f.user, "Private", map[string]any{"outlineCollectionId": ""})
	f.process(t, events.Event{Name: "documents.publish", DocumentID: doc.Id})

	// The post integration of another collection must not receive it.
	if msgs := f.posted(t); len(msgs) != 0 {
		t.Fatalf("expected nothing posted, got %v", msgs)
	}
}

func TestProcessorPostsSummaryOfDocumentWithoutStoredContent(t *testing.T) {
	f := setup(t)
	f.postIntegration(t, f.open, "documents.publish")
	doc := f.doc(t, f.user, "Imported", map[string]any{"content": nil, "text": "Imported\n\nSecond line"})
	f.process(t, events.Event{Name: "documents.publish", DocumentID: doc.Id})
	msgs := f.posted(t)
	if len(msgs) != 1 {
		t.Fatalf("expected one post, got %v", msgs)
	}
	if a := msgs[0]["attachments"].([]any)[0].(map[string]any); a["text"] != "Second line" {
		t.Fatalf("expected the summary read from the text, got %v", a)
	}
}

func TestProcessorPostsUpdates(t *testing.T) {
	f := setup(t)
	f.postIntegration(t, f.open, "documents.update")

	// An update right after publishing is not posted.
	fresh := f.doc(t, f.user, "Fresh", nil)
	f.process(t, events.Event{Name: "revisions.create", DocumentID: fresh.Id})

	editor := f.member(t, nil)
	old := f.doc(t, f.user, "Old", map[string]any{"publishedAt": types.NowDateTime().Add(-time.Hour), "lastModifiedById": editor.Id})
	f.process(t, events.Event{Name: "revisions.create", DocumentID: old.Id})
	msgs := f.posted(t)
	if len(msgs) != 1 || msgs[0]["text"] != editor.GetString("name")+` updated "Old"` {
		t.Fatalf("unexpected messages %v", msgs)
	}
}

func TestProcessorWelcomesNewPostIntegration(t *testing.T) {
	f := setup(t)
	f.open.Set("description", "All things engineering")
	if err := f.app.Save(f.open); err != nil {
		t.Fatal(err)
	}
	i := f.postIntegration(t, f.open, "documents.publish")
	f.process(t, events.Event{Name: "integrations.create", ModelID: i.Id})

	// Other integrations are not welcomed.
	command := f.integration(t, f.user, "command", "command-token", nil)
	f.process(t, events.Event{Name: "integrations.create", ModelID: command.Id})

	msgs := f.posted(t)
	if len(msgs) != 1 || msgs[0]["text"] != "👋 Hey there! When documents are published or updated in the *Engineering* collection on Outline they will be posted to this channel!" {
		t.Fatalf("unexpected messages %v", msgs)
	}
	a := msgs[0]["attachments"].([]any)[0].(map[string]any)
	if a["title"] != "Engineering" || a["title_link"] != baseURL+"/collection/engineering-eng0000001" ||
		a["text"] != "All things engineering" || a["color"] != "#FF0000" {
		t.Fatalf("unexpected attachment %v", a)
	}
}

func TestProcessorShouldQueue(t *testing.T) {
	f := setup(t)
	publish := events.Event{Name: "documents.publish", TeamID: f.team.Id}
	update := events.Event{Name: "revisions.create", TeamID: f.team.Id}
	if !f.p.shouldQueue(f.app, events.Event{Name: "integrations.create"}) || f.p.shouldQueue(f.app, publish) {
		t.Fatal("expected only integrations.create queued without post integrations")
	}
	f.postIntegration(t, f.open, "documents.update")
	if f.p.shouldQueue(f.app, publish) || !f.p.shouldQueue(f.app, update) {
		t.Fatal("expected only the subscribed event queued")
	}
}

func TestProcessorDelaysPostForSummary(t *testing.T) {
	f := setupWith(t, func(c *Config) { c.SummaryDelay = time.Hour })
	i := f.postIntegration(t, f.open, "documents.publish")
	doc := f.doc(t, f.user, "Launch plan", nil)
	ev := events.Event{Name: "documents.publish", DocumentID: doc.Id}
	f.process(t, ev)
	if msgs := f.posted(t); len(msgs) != 0 {
		t.Fatalf("expected the post delayed, got %v", msgs)
	}
	var payload string
	if err := f.app.DB().Select("payload").From(jobs.Collection).Where(dbx.HashExp{"name": "SlackPostDocumentTask"}).Row(&payload); err != nil {
		t.Fatalf("expected a delayed SlackPostDocumentTask: %v", err)
	}
	var props postProps
	if err := json.Unmarshal([]byte(payload), &props); err != nil || props.IntegrationID != i.Id || props.Event.DocumentID != doc.Id {
		t.Fatalf("unexpected props %s (%v)", payload, err)
	}
	if err := f.p.performPostDocument(context.Background(), f.app, props); err != nil {
		t.Fatal(err)
	}
	if msgs := f.posted(t); len(msgs) != 1 {
		t.Fatalf("expected one post, got %v", msgs)
	}
}
