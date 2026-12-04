// Package slack ports the Slack plugin (plugins/slack/server) apart from
// sign-in with Slack, which is in internal/auth:
//
//   - GET /auth/slack.post finishes the OAuth flows that connect Slack: a
//     channel that collection updates are posted to (post), the /outline
//     command and link unfurls for the workspace (command), and a user's own
//     Slack account (linkedAccount).
//   - POST /api/hooks.slack, hooks.interactive and hooks.unfurl answer the
//     /outline command, the "Post to Channel" button and links to documents
//     shared in Slack. Slack signs them with SLACK_VERIFICATION_TOKEN.
//   - SlackProcessor posts published and updated documents to the channels
//     connected to their collection.
//
// The plugin is on only when SLACK_CLIENT_ID and SLACK_CLIENT_SECRET are
// set, as in the Node server.
package slack

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/env"
	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Service is the integrations' service (IntegrationService.Slack).
const Service = "slack"

// Config configures the plugin (plugins/slack/server/env.ts).
type Config struct {
	// ClientID and ClientSecret are the Slack app's OAuth credentials
	// (SLACK_CLIENT_ID and SLACK_CLIENT_SECRET, or the older SLACK_KEY and
	// SLACK_SECRET). The plugin is off without them.
	ClientID, ClientSecret string

	// VerificationToken checks that hooks come from Slack
	// (SLACK_VERIFICATION_TOKEN).
	VerificationToken string

	// MessageActions adds a "Post to Channel" button to search results
	// (SLACK_MESSAGE_ACTIONS).
	MessageActions bool

	// AppName names the app in replies (APP_NAME), "Outline" by default.
	AppName string

	// APIURL is Slack's Web API, https://slack.com/api by default.
	APIURL string

	// Client calls Slack's API and its incoming webhooks. By default it is
	// a fetch client that refuses private addresses.
	Client *http.Client

	// SummaryDelay is how long SlackProcessor waits before posting a
	// document, so its summary can be generated first: 5 seconds. The post
	// is a delayed job, which holds no worker. With no delay the document
	// is posted right away.
	SummaryDelay time.Duration

	// Translator translates replies into the user's language.
	Translator *mail.Translator
}

// ConfigFromEnv reads the Node server's environment variables.
func ConfigFromEnv() Config {
	return Config{
		ClientID:          cmp.Or(env.Get("SLACK_CLIENT_ID"), env.Get("SLACK_KEY")),
		ClientSecret:      cmp.Or(env.Get("SLACK_CLIENT_SECRET"), env.Get("SLACK_SECRET")),
		VerificationToken: env.Get("SLACK_VERIFICATION_TOKEN"),
		MessageActions:    envBool("SLACK_MESSAGE_ACTIONS"),
		AppName:           env.Get("APP_NAME"),
		SummaryDelay:      5 * time.Second,
		Translator:        mail.TranslatorFromEnv(),
	}
}

// Enabled reports whether the plugin is configured.
func (c Config) Enabled() bool { return c.ClientID != "" && c.ClientSecret != "" }

// Register binds the routes and the processor when the plugin is
// configured. deps must already have its defaults applied.
func Register(app core.App, deps service.Deps, q *jobs.Queue, cfg Config) {
	if cfg.Enabled() {
		newPlugin(app, deps, q, cfg)
	}
}

// envBool is toBoolean in server/env.ts: the variable read as a JSON value,
// by truthiness, so "1" works as well as "true". It is false when the
// variable is not set or not JSON.
func envBool(name string) bool {
	var v any
	if s := env.Get(name); s == "" || json.Unmarshal([]byte(s), &v) != nil {
		return false
	}
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v != ""
	}
	return true
}

// fetchTimeout is SlackProcessor.fetchTimeout, also used for API calls.
const fetchTimeout = 10 * time.Second

// maxAPIResponse is the most of a Slack API response read; the reader
// stops there rather than buffering an unbounded body.
const maxAPIResponse = 1 << 20

func (c Config) withDefaults() Config {
	c.AppName = cmp.Or(c.AppName, "Outline")
	c.APIURL = strings.TrimRight(cmp.Or(c.APIURL, "https://slack.com/api"), "/")
	if c.Client == nil {
		c.Client = fetch.NewClient(fetch.Options{Timeout: fetchTimeout})
	}
	if c.Translator == nil {
		c.Translator = mail.NewTranslator("", "")
	}
	return c
}

// plugin holds what the routes and the processor share.
type plugin struct {
	cfg  Config
	deps service.Deps

	// postDocument posts a document once its summary had time to be
	// generated (SlackProcessor's sleep, as a delayed job).
	postDocument jobs.Task[postProps]
}

func newPlugin(app core.App, deps service.Deps, q *jobs.Queue, cfg Config) *plugin {
	p := &plugin{cfg: cfg.withDefaults(), deps: deps}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		p.bindRoutes(se)
		return se.Next()
	})
	q.ProcessorIf("SlackProcessor", processorEvents, p.shouldQueue, p.process)
	p.postDocument = jobs.Define(q, "SlackPostDocumentTask", jobs.TaskOptions{}, p.performPostDocument)
	return p
}

// --- Slack's Web API (plugins/slack/server/slack.ts) -----------------------

// postJSON posts a JSON body to url, with the headers.
func (p *plugin) postJSON(ctx context.Context, url string, header http.Header, body any) (*http.Response, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	return p.cfg.Client.Do(req)
}

// post calls a Slack API method with a JSON body and the bearer token.
func (p *plugin) post(ctx context.Context, method, token string, body any) error {
	res, err := p.postJSON(ctx, p.cfg.APIURL+"/"+method, http.Header{"Authorization": {"Bearer " + token}}, body)
	return decodeAPIResponse(res, err, nil)
}

// oauthAccess is the response of oauth.access.
type oauthAccess struct {
	AccessToken     string `json:"access_token"`
	Scope           string `json:"scope"`
	TeamID          string `json:"team_id"`
	UserID          string `json:"user_id"`
	IncomingWebhook struct {
		URL       string `json:"url"`
		Channel   string `json:"channel"`
		ChannelID string `json:"channel_id"`
	} `json:"incoming_webhook"`
}

// oauthAccess exchanges an OAuth code for an access token. The client
// credentials go in a Basic authorization header, never in the body.
func (p *plugin) oauthAccess(ctx context.Context, code, redirectURI string) (*oauthAccess, error) {
	form := url.Values{"redirect_uri": {redirectURI}, "code": {code}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.APIURL+"/oauth.access", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(p.cfg.ClientID, p.cfg.ClientSecret)
	out := &oauthAccess{}
	res, err := p.cfg.Client.Do(req)
	return out, decodeAPIResponse(res, err, out)
}

// decodeAPIResponse reads a Slack API response into out, when not nil.
// Every failure, including a response that is not ok, is an invalid
// request error, as in the plugin.
func decodeAPIResponse(res *http.Response, err error, out any) error {
	if err != nil {
		return api.InvalidRequestError(err.Error())
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxAPIResponse+1))
	if err != nil {
		return api.InvalidRequestError(err.Error())
	}
	if len(raw) > maxAPIResponse {
		return api.InvalidRequestError("Slack response too large")
	}
	var status struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &status); err != nil {
		return api.InvalidRequestError(err.Error())
	}
	if !status.OK {
		return api.InvalidRequestError(status.Error)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// teamURL is Team.url.
func (p *plugin) teamURL(team *core.Record) string { return auth.TeamURL(p.deps.Auth, team) }
