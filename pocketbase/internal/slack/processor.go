package slack

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// SlackProcessor (plugins/slack/server/processors/SlackProcessor.ts) posts
// to the channels of post integrations: a welcome when one is created, and
// each document published or updated in the integration's collection.

var processorEvents = []string{"documents.publish", "revisions.create", "integrations.create"}

// integrationEvent is the integration event a document event is posted
// for: revisions are document updates.
func integrationEvent(name string) string {
	if name == "revisions.create" {
		return "documents.update"
	}
	return name
}

// shouldQueue is SlackProcessor.shouldQueue: document events are only
// processed when a post integration subscribes to them, in the event's
// collection when it names one.
func (p *plugin) shouldQueue(app core.App, ev events.Event) bool {
	if ev.Name == "integrations.create" {
		return true
	}
	integration, err := postIntegration(app, ev.TeamID, ev.CollectionID, integrationEvent(ev.Name))
	if err != nil {
		app.Logger().Warn("SlackProcessor: failed to read integrations", "error", err)
		return true
	}
	return integration != nil
}

func (p *plugin) process(ctx context.Context, app core.App, ev events.Event) error {
	if ev.Name == "integrations.create" {
		return p.integrationCreated(ctx, app, ev)
	}
	return p.documentUpdated(ctx, app, ev)
}

// postIntegration is the team's Slack post integration subscribed to the
// event, in the collection when one is given, or nil when there is none.
func postIntegration(app core.App, teamID, collectionID, event string) (*core.Record, error) {
	where := dbx.HashExp{"teamId": teamID, "service": Service, "type": policy.IntegrationTypePost, "deletedAt": ""}
	if collectionID != "" {
		where["outlineCollectionId"] = collectionID
	}
	rec := &core.Record{}
	err := app.RecordQuery(integrations.Collection).AndWhere(where).
		AndWhere(dbx.NewExp("EXISTS (SELECT 1 FROM json_each([[events]]) WHERE value = {:event})", dbx.Params{"event": event})).
		Limit(1).One(rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

// integrationCreated welcomes a new post integration in its channel.
func (p *plugin) integrationCreated(ctx context.Context, app core.App, ev events.Event) error {
	integration, err := auth.LiveRecord(app, integrations.Collection, ev.ModelID)
	if err != nil || integration == nil || integration.GetString("service") != Service || integration.GetString("type") != policy.IntegrationTypePost {
		return err
	}
	collection, err := auth.LiveRecord(app, "collections", integration.GetString("outlineCollectionId"))
	if err != nil || collection == nil {
		return err
	}
	name := collection.GetString("name")
	attachment := map[string]any{
		"title":      name,
		"title_link": p.deps.Auth.URL + urls.CollectionPath(name, collection.GetString("urlId")),
		"text":       present.Nullable(collection.GetString("description")),
	}
	if color := collection.GetString("color"); color != "" {
		attachment["color"] = color
	}
	return p.postToWebhook(ctx, integration, map[string]any{
		"text": fmt.Sprintf("👋 Hey there! When documents are published or updated in the *%s* collection on %s they will be posted to this channel!",
			name, p.cfg.AppName),
		"attachments": []any{attachment},
	})
}

// postProps are the props of SlackPostDocumentTask.
type postProps struct {
	Event         events.Event `json:"event"`
	IntegrationID string       `json:"integrationId"`
}

// documentUpdated posts a published or updated document to the channel of
// its collection's post integration, once its summary had time to be
// generated.
func (p *plugin) documentUpdated(ctx context.Context, app core.App, ev events.Event) error {
	// Never post batch imports.
	if ev.Name == "documents.publish" && ev.Data["source"] == "import" {
		return nil
	}
	doc, err := auth.LiveRecord(app, "documents", ev.DocumentID)
	if err != nil || doc == nil {
		return err
	}
	published := doc.GetDateTime("publishedAt")
	if published.IsZero() {
		return nil
	}

	// An update within a minute of publishing is not posted separately.
	if ev.Name == "revisions.create" && doc.GetDateTime("updatedAt").Time().Sub(published.Time()) < time.Minute {
		return nil
	}

	// Post integrations belong to a collection, so a document outside one is
	// never posted (Node looks for collectionId IS NULL). postIntegration
	// would otherwise match the post integration of any collection.
	collectionID := doc.GetString("outlineCollectionId")
	if collectionID == "" {
		return nil
	}
	integration, err := postIntegration(app, doc.GetString("teamId"), collectionID, integrationEvent(ev.Name))
	if err != nil || integration == nil {
		return err
	}
	props := postProps{Event: ev, IntegrationID: integration.Id}
	if p.cfg.SummaryDelay == 0 {
		return p.performPostDocument(ctx, app, props)
	}
	return p.postDocument.ScheduleWith(app, props, jobs.Options{Delay: p.cfg.SummaryDelay})
}

// performPostDocument posts the document of the event as it is now, unless
// it was unpublished or deleted meanwhile.
func (p *plugin) performPostDocument(ctx context.Context, app core.App, props postProps) error {
	ev := props.Event
	integration, err := auth.LiveRecord(app, integrations.Collection, props.IntegrationID)
	if err != nil || integration == nil {
		return err
	}
	doc, err := auth.LiveRecord(app, "documents", ev.DocumentID)
	if err != nil || doc == nil || doc.GetDateTime("publishedAt").IsZero() {
		return err
	}
	team, err := auth.LiveRecord(app, "teams", ev.TeamID)
	if err != nil || team == nil {
		return err
	}

	verb, authorID := "updated", doc.GetString("lastModifiedById")
	if ev.Name == "documents.publish" {
		verb, authorID = "published", doc.GetString("createdById")
	}
	author := ""
	if u, err := app.FindRecordById("users", authorID); err == nil {
		author = u.GetString("name")
	}
	collection, err := auth.LiveRecord(app, "collections", doc.GetString("outlineCollectionId"))
	if err != nil {
		return err
	}
	attachment, err := p.messageAttachment(ctx, doc, team, collection, "", nil)
	if err != nil {
		return err
	}
	return p.postToWebhook(ctx, integration, map[string]any{
		"text":        fmt.Sprintf("%s %s \"%s\"", author, verb, content.DisplayTitle(doc)),
		"attachments": []any{attachment},
	})
}

// postToWebhook posts a message to the integration's incoming webhook. As
// in the plugin, Slack's answer is not checked.
func (p *plugin) postToWebhook(ctx context.Context, integration *core.Record, message map[string]any) error {
	var settings struct {
		URL string `json:"url"`
	}
	_ = integration.UnmarshalJSONField("settings", &settings)
	res, err := p.postJSON(ctx, settings.URL, nil, message)
	if err != nil {
		return err
	}
	return res.Body.Close()
}
