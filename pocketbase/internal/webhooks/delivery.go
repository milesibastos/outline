package webhooks

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Delivery limits, as in DeliverWebhookTask.
const (
	deliveryTimeout = 5 * time.Second
	// maxResponseRead is the most of a response read; a longer body is
	// not stored at all, as node-fetch's size option fails the read.
	maxResponseRead = 64 * 1024
	// maxResponseStored is the most of a response body stored.
	maxResponseStored = 1024
	// minDeliveriesForAnalysis is how many deliveries the failure window
	// needs before a subscription can be disabled.
	minDeliveriesForAnalysis = 10
)

// DeliveryConfig configures webhook delivery.
type DeliveryConfig struct {
	// FailureWindow and FailureRate disable a subscription when at least
	// FailureRate percent of its deliveries in the last FailureWindow
	// failed (WEBHOOK_FAILURE_TIME_WINDOW in seconds, default a day;
	// WEBHOOK_FAILURE_RATE_THRESHOLD, default 80).
	FailureWindow time.Duration
	FailureRate   float64

	// Client sends the deliveries. By default it refuses private
	// addresses unless ALLOWED_PRIVATE_IP_ADDRESSES lists them, and does
	// not follow redirects.
	Client *http.Client
}

// DeliveryConfigFromEnv reads the Node server's environment variables.
func DeliveryConfigFromEnv() DeliveryConfig {
	c := DeliveryConfig{FailureWindow: 24 * time.Hour, FailureRate: 80}
	if s, err := strconv.ParseFloat(os.Getenv("WEBHOOK_FAILURE_TIME_WINDOW"), 64); err == nil {
		c.FailureWindow = time.Duration(s * float64(time.Second))
	}
	if r, err := strconv.ParseFloat(os.Getenv("WEBHOOK_FAILURE_RATE_THRESHOLD"), 64); err == nil {
		c.FailureRate = r
	}
	return c
}

// deliverer is WebhookProcessor and DeliverWebhookTask.
type deliverer struct {
	deps    service.Deps
	cfg     DeliveryConfig
	deliver jobs.Task[deliverProps]
}

// deliverProps are DeliverWebhookTask's props.
type deliverProps struct {
	SubscriptionID string       `json:"subscriptionId"`
	Event          events.Event `json:"event"`
}

// RegisterTasks registers WebhookProcessor, which queues a
// DeliverWebhookTask for each enabled subscription an event matches, and
// DeliverWebhookTask. deps must already have its defaults applied.
func RegisterTasks(q *jobs.Queue, deps service.Deps, cfg DeliveryConfig) {
	newDeliverer(q, deps, cfg)
}

func newDeliverer(q *jobs.Queue, deps service.Deps, cfg DeliveryConfig) *deliverer {
	if cfg.Client == nil {
		cfg.Client = fetch.NewClient(fetch.Options{Timeout: deliveryTimeout})
		// redirect: "error".
		cfg.Client.CheckRedirect = func(*http.Request, []*http.Request) error {
			return errors.New("redirects are not followed")
		}
	}
	d := &deliverer{deps: deps, cfg: cfg}
	d.deliver = jobs.Define(q, "DeliverWebhookTask", jobs.TaskOptions{}, d.perform)
	q.ProcessorIf("WebhookProcessor", []string{"*"}, shouldQueue, d.process)
	return d
}

// process is WebhookProcessor.perform.
func (d *deliverer) process(_ context.Context, app core.App, ev events.Event) error {
	subs, err := matching(app, ev)
	if err != nil || len(subs) == 0 {
		return err
	}
	if personal, err := inPersonalCollection(app, ev); err != nil || personal {
		return err
	}
	for _, id := range subs {
		if err := d.deliver.Schedule(app, deliverProps{SubscriptionID: id, Event: ev}); err != nil {
			return err
		}
	}
	return nil
}

// shouldQueue is WebhookProcessor.shouldQueue: only events of teams with an
// enabled subscription that matches them get a job, and events that are
// never delivered get none.
func shouldQueue(app core.App, ev events.Event) bool {
	subs, err := matching(app, ev)
	return err == nil && len(subs) > 0
}

// matching returns the ids of the team's enabled subscriptions that want
// the event (findEnabledByTeamId and matchEvent), or none for an event that
// is never delivered. Node caches the subscriptions in Redis; here the
// (teamId, enabled) index answers.
func matching(app core.App, ev events.Event) ([]string, error) {
	if ev.TeamID == "" || ignored[ev.Name] {
		return nil, nil
	}
	var rows []struct {
		ID     string `db:"id"`
		Events string `db:"events"`
	}
	err := app.DB().Select("id", "events").From(Subscriptions).
		Where(teamScope(ev.TeamID)).AndWhere(dbx.HashExp{"enabled": true}).All(&rows)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, r := range rows {
		var names []string
		_ = json.Unmarshal([]byte(r.Events), &names)
		if MatchEvent(names, ev.Name) {
			ids = append(ids, r.ID)
		}
	}
	return ids, nil
}

// MatchEvent is WebhookSubscription.matchEvent: "*" alone matches every
// event, and a name matches itself and the events under it ("documents"
// matches "documents.create").
func MatchEvent(names []string, event string) bool {
	if len(names) == 1 && names[0] == "*" {
		return true
	}
	return slices.ContainsFunc(names, func(n string) bool {
		return n == event || strings.HasPrefix(event, n+".")
	})
}

// inPersonalCollection is WebhookEventHelper.isInPersonalCollection: events
// about a personal collection, or a document, attachment or file operation
// in one, never go to workspace webhooks, as any admin can change where a
// webhook delivers to.
func inPersonalCollection(app core.App, ev events.Event) (bool, error) {
	var collectionIDs []string
	if ev.CollectionID != "" {
		collectionIDs = append(collectionIDs, ev.CollectionID)
	}
	documentID := ev.DocumentID
	find := func(table string) *core.Record {
		if ev.ModelID == "" {
			return nil
		}
		rec, _ := app.FindRecordById(table, ev.ModelID)
		return rec
	}
	switch {
	case strings.HasPrefix(ev.Name, "collections.") && ev.ModelID != "":
		collectionIDs = append(collectionIDs, ev.ModelID)
	case strings.HasPrefix(ev.Name, "fileOperations."):
		if f := find("file_operations"); f != nil {
			if c := f.GetString("outlineCollectionId"); c != "" {
				collectionIDs = append(collectionIDs, c)
			}
			documentID = cmp.Or(documentID, f.GetString("documentId"))
		}
	case strings.HasPrefix(ev.Name, "attachments."):
		if a := find("attachments"); a != nil {
			documentID = cmp.Or(documentID, a.GetString("documentId"))
		}
	}
	// The document may have moved since the event, so its current
	// collection is checked too.
	if documentID != "" {
		if d, err := app.FindRecordById("documents", documentID); err == nil && d.GetString("outlineCollectionId") != "" {
			collectionIDs = append(collectionIDs, d.GetString("outlineCollectionId"))
		}
	}
	if len(collectionIDs) == 0 {
		return false, nil
	}
	n, err := app.CountRecords("collections",
		dbx.In("id", list.ToInterfaceSlice(collectionIDs)...), dbx.Not(dbx.HashExp{"ownerId": ""}))
	return n > 0, err
}

// perform is DeliverWebhookTask.perform.
func (d *deliverer) perform(ctx context.Context, app core.App, p deliverProps) error {
	sub, err := app.FindRecordById(Subscriptions, p.SubscriptionID)
	if err != nil {
		// rejectOnEmpty: the job fails, and is retried, as in Node.
		return fmt.Errorf("webhook subscription %s: %w", p.SubscriptionID, err)
	}
	if !sub.GetBool("enabled") || !sub.GetDateTime("deletedAt").IsZero() {
		app.Logger().Info("WebhookSubscription was disabled before delivery", "event", p.Event.Name, "subscriptionId", sub.Id)
		return nil
	}
	// Checked again, as a document can move into a personal collection
	// after the delivery was queued.
	if personal, err := inPersonalCollection(app, p.Event); err != nil || personal {
		if personal {
			app.Logger().Info("Skipped webhook for personal collection event", "event", p.Event.Name, "subscriptionId", sub.Id)
		}
		return err
	}
	payload, ok, err := d.payload(ctx, app, p.Event)
	if err != nil || !ok {
		return err
	}
	return d.send(ctx, app, sub, p.Event, payload)
}

// send is sendWebhook: it records a delivery, posts the event to the
// subscription's url and stores the outcome, then disables the
// subscription when it fails too often.
func (d *deliverer) send(ctx context.Context, app core.App, sub *core.Record, ev events.Event, payload map[string]any) error {
	delivery, err := records.NewIn(app, Deliveries)
	if err != nil {
		return err
	}
	delivery.Set("webhookSubscriptionId", sub.Id)
	delivery.Set("status", "pending")
	if err := app.Save(delivery); err != nil {
		return err
	}

	// presentWebhook.
	body, err := json.Marshal(map[string]any{
		"id":                    delivery.Id,
		"actorId":               ev.ActorID,
		"webhookSubscriptionId": sub.Id,
		"createdAt":             present.Time(delivery.GetDateTime("createdAt")),
		"event":                 ev.Name,
		"payload":               payload,
	})
	if err != nil {
		return err
	}
	headers := map[string]string{"Content-Type": "application/json"}
	secret, err := Secret(d.deps.SecretKey, sub)
	if err != nil {
		return err
	}
	if secret != "" {
		headers["Outline-Signature"] = Signature(secret, body, time.Now())
	}

	res, err := d.post(ctx, sub.GetString("url"), body, headers)
	if err != nil {
		app.Logger().Warn("Failed to send webhook", "event", ev.Name, "deliveryId", delivery.Id, "error", err)
	}
	status := "failed"
	if res.statusCode >= 200 && res.statusCode < 300 {
		status = "success"
	}

	delivery.Set("status", status)
	if res.statusCode != 0 {
		delivery.Set("statusCode", res.statusCode)
	}
	delivery.Set("requestBody", json.RawMessage(body))
	delivery.Set("requestHeaders", headers)
	delivery.Set("responseBody", res.body)
	delivery.Set("responseHeaders", res.headers)
	if err := app.Save(delivery); err != nil {
		return err
	}
	if status == "failed" {
		if err := d.checkAndDisable(app, sub); err != nil {
			app.Logger().Error("Failed to check and disable recent deliveries", "deliveryId", delivery.Id, "error", err)
		}
	}
	return nil
}

// response is what a delivery stores of the subscriber's response.
type response struct {
	statusCode int
	headers    map[string]string
	body       string
}

// post sends body to url. The response has no status code when the
// request failed.
func (d *deliverer) post(ctx context.Context, url string, body []byte, headers map[string]string) (response, error) {
	out := response{headers: map[string]string{}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := d.cfg.Client.Do(req)
	if err != nil {
		return out, err
	}
	defer res.Body.Close()
	out.statusCode = res.StatusCode
	for k := range res.Header {
		out.headers[strings.ToLower(k)] = res.Header.Get(k)
	}
	out.body = readBody(res.Body)
	return out, nil
}

// readBody reads up to maxResponseRead bytes and keeps the first
// maxResponseStored. A longer body is dropped, as node-fetch fails reading
// past its size limit and the delivery keeps an empty body.
func readBody(r io.Reader) string {
	b, err := io.ReadAll(io.LimitReader(r, maxResponseRead+1))
	if err != nil || len(b) > maxResponseRead {
		return ""
	}
	return string(b[:min(len(b), maxResponseStored)])
}

// Signature is WebhookSubscription.signature: "t=<ms>,s=<hex HMAC-SHA256 of
// "<ms>.<body>">".
func Signature(secret string, body []byte, now time.Time) string {
	ts := strconv.FormatInt(now.UnixMilli(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	return "t=" + ts + ",s=" + hex.EncodeToString(mac.Sum(nil))
}

// checkAndDisable is checkAndDisableSubscription: a subscription whose
// recent deliveries mostly failed is disabled, and its creator is emailed.
func (d *deliverer) checkAndDisable(app core.App, sub *core.Record) error {
	since := types.NowDateTime().Add(-d.cfg.FailureWindow)
	var counts struct {
		Total  int `db:"total"`
		Failed int `db:"failed"`
	}
	err := app.DB().NewQuery(`SELECT COUNT(*) AS total, COUNT(CASE WHEN status = 'failed' THEN 1 END) AS failed
		FROM webhook_deliveries WHERE webhookSubscriptionId = {:id} AND createdAt >= {:since}`).
		Bind(dbx.Params{"id": sub.Id, "since": since.String()}).One(&counts)
	if err != nil || counts.Total == 0 {
		return err
	}
	rate := float64(counts.Failed) / float64(counts.Total) * 100
	if counts.Failed > 0 {
		app.Logger().Info("Webhook failure analysis", "subscriptionId", sub.Id, "totalDeliveries", counts.Total,
			"failedDeliveries", counts.Failed, "failureRate", rate, "threshold", d.cfg.FailureRate)
	}
	if rate < d.cfg.FailureRate || counts.Total < minDeliveriesForAnalysis {
		return nil
	}
	app.Logger().Warn("Disabling webhook due to high failure rate", "subscriptionId", sub.Id, "failureRate", rate)
	sub.Set("enabled", false)
	if err := app.Save(sub); err != nil {
		return err
	}

	creator, err := app.FindRecordById("users", sub.GetString("createdById"))
	if err != nil || !creator.GetDateTime("suspendedAt").IsZero() {
		return nil
	}
	team, err := app.FindRecordById("teams", sub.GetString("teamId"))
	if err != nil {
		return nil
	}
	return d.emailDisabled(app, creator, auth.TeamURL(d.deps.Auth, team), sub.GetString("name"))
}

// emailDisabled queues WebhookDisabledEmail as the Node server does: an
// EmailTask job with the template's name and props, which internal/mail
// sends once its templates are ported (PR #40). Nothing is queued when
// email is not configured.
func (d *deliverer) emailDisabled(app core.App, to *core.Record, teamURL, webhookName string) error {
	if !mail.Enabled(app) {
		return nil
	}
	return d.deps.Jobs.Enqueue(app, "EmailTask", map[string]any{
		"templateName": "WebhookDisabledEmail",
		"props": map[string]any{
			"to":          to.GetString("email"),
			"language":    to.GetString("language"),
			"teamUrl":     teamURL,
			"webhookName": webhookName,
		},
	})
}
