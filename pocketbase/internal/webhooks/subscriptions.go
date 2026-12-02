// Package webhooks ports Outline's webhooks plugin (plugins/webhooks): the
// webhookSubscriptions.* endpoints and the deliveries of events to the
// subscribed urls. CleanupWebhookDeliveriesTask is in internal/cleanup.
//
// A subscription's signing secret is encrypted with SECRET_KEY as the Node
// server's @Encrypted columns are (see internal/vault), so subscriptions
// imported from Postgres keep their secrets.
//
// Deliveries run on the job queue: WebhookProcessor gets every audit event
// of a team with a matching subscription and queues a DeliverWebhookTask
// for each one, which posts the payload, records a webhook_deliveries row
// and disables subscriptions that keep failing (see delivery.go).
package webhooks

import (
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/vault"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Collections of the plugin.
const (
	Subscriptions = "webhook_subscriptions"
	Deliveries    = "webhook_deliveries"
)

// Audited are the collections the endpoints write.
var Audited = []string{Subscriptions}

// WebhookSubscriptionValidation (shared/validations.ts).
const (
	maxSubscriptions = 10
	maxNameLength    = 255
	maxURLLength     = 1024
)

// sortColumns are the WebhookSubscription model's attributes, which
// webhookSubscriptions.list sorts by.
var sortColumns = []string{
	"id", "name", "url", "enabled", "events", "secret", "createdById", "teamId",
	"createdAt", "updatedAt", "deletedAt",
}

// Register binds the webhookSubscriptions.* endpoints. deps must already
// have its defaults applied (service.Deps.WithDefaults).
func Register(app core.App, deps service.Deps) {
	h := &handlers{deps: deps}
	routes := []service.Route{
		{Name: "webhookSubscriptions.list", Fn: h.list, Role: policy.RoleAdmin},
		{Name: "webhookSubscriptions.create", Fn: apiOrApp(h.create), Role: policy.RoleAdmin},
		{Name: "webhookSubscriptions.update", Fn: apiOrApp(h.update), Role: policy.RoleAdmin},
		{Name: "webhookSubscriptions.delete", Fn: apiOrApp(h.delete), Role: policy.RoleAdmin},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		if err := vault.CheckKey(deps.SecretKey); err != nil {
			se.App.Logger().Warn("SECRET_KEY is not 64 hex characters: webhook subscriptions with a signing secret cannot be saved or listed")
		}
		service.Bind(se.Router, deps, routes)
		return se.Next()
	})
}

type handlers struct {
	deps service.Deps
}

// apiOrApp only lets in sessions and API keys, as auth({ type: [API, APP] })
// does: OAuth apps cannot change where events are sent.
func apiOrApp(fn service.Handler) service.Handler {
	return func(r *service.Request, b api.Body) error {
		if t := auth.CurrentAuthType(r.E); t != auth.AuthTypeAPI && t != auth.AuthTypeApp {
			return &api.Error{Status: http.StatusForbidden, ID: "authorization_error", Message: "Invalid authentication type"}
		}
		return fn(r, b)
	}
}

func (h *handlers) list(r *service.Request, b api.Body) error {
	if !policy.CanListWebhookSubscriptions(r.Actor) {
		return api.AuthorizationError()
	}
	p, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	sort, direction, err := api.ReadSort(b, "createdAt", sortColumns)
	if err != nil {
		return err
	}
	query, err := b.String("query")
	if err != nil {
		return err
	}
	cond := teamScope(r.Actor.TeamID())
	if query != "" {
		// unaccent has no SQLite equivalent.
		cond = dbx.And(cond, dbx.NewExp("instr(lower([[name]]), lower({:query})) > 0", dbx.Params{"query": query}))
	}
	find := func(offset, limit int) ([]*core.Record, error) {
		var rows []*core.Record
		err := r.E.App.RecordQuery(Subscriptions).AndWhere(cond).
			OrderBy("[[" + sort + "]] " + direction).Offset(int64(offset)).Limit(int64(limit)).All(&rows)
		return rows, err
	}
	count := func() (int, error) {
		n, err := r.E.App.CountRecords(Subscriptions, cond)
		return int(n), err
	}
	rows, page, err := api.PageQuery(r.E, p, find, count)
	if err != nil {
		return err
	}
	data, err := presentSubscriptions(r.E.App, h.deps.SecretKey, rows, r.Actor.User)
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"pagination": page, "data": data})
}

// input is the body of create and update.
type input struct {
	name, url string
	events    []string

	// secret is set when the body sent one; an empty string or null clears
	// it.
	secret *string
}

func (h *handlers) readInput(b api.Body) (input, error) {
	var in input
	var err error
	if in.name, err = b.Required("name"); err != nil {
		return in, err
	}
	if in.url, err = b.Required("url"); err != nil {
		return in, err
	}
	if err := h.checkURL(in.url); err != nil {
		return in, err
	}
	events, ok, err := api.Get[[]*string](b, "events")
	if err != nil {
		return in, err
	}
	if !ok {
		return in, api.ValidationError("events: Required")
	}
	in.events = []string{}
	for _, e := range events {
		// z.array(z.string()) refuses null items.
		if e == nil {
			return in, api.ValidationError("events: invalid value")
		}

		// compact() drops empty names.
		if *e != "" {
			in.events = append(in.events, *e)
		}
	}
	if b.Has("secret") {
		s, err := b.String("secret")
		if err != nil {
			return in, err
		}
		in.secret = &s
	}
	if strings.TrimFunc(in.name, isJSSpace) == "" {
		return in, api.ValidationError("name: Validation notEmpty on name failed")
	}
	if len([]rune(in.name)) > maxNameLength {
		return in, api.ValidationError("Webhook name must be %d characters or less", maxNameLength)
	}
	return in, nil
}

// checkURL is the url schema (z.url(), its length, https when cloud hosted)
// and the model's IsUrl (validator's isURL): http or https, a valid host
// name or IP address and port, with a top-level domain when cloud hosted.
func (h *handlers) checkURL(raw string) error {
	if len([]rune(raw)) > maxURLLength {
		return api.ValidationError("url: Webhook url must be %d characters or less", maxURLLength)
	}
	u, err := url.Parse(raw)
	if err != nil || !api.IsURL(raw) || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return api.ValidationError("url: Invalid URL")
	}
	if h.deps.Auth.CloudHosted && u.Scheme != "https" {
		return api.ValidationError("url: Webhook url must use https")
	}
	if strings.ContainsFunc(raw, isJSSpace) || strings.ContainsAny(raw, "<>") ||
		!validPort(u.Port()) || !validHost(u.Hostname(), h.deps.Auth.CloudHosted) {
		return api.ValidationError("url: Must be a valid url")
	}
	return nil
}

// tldPattern is the top-level domain isFQDN requires with require_tld.
var tldPattern = regexp.MustCompile(`^(?i:[a-z\x{00A1}-\x{00A8}\x{00AA}-\x{D7FF}\x{F900}-\x{FDCF}\x{FDF0}-\x{FFEF}]{2,}|xn[a-z0-9-]{2,})$`)

// labelPattern is the characters isFQDN allows in a host name's label.
var labelPattern = regexp.MustCompile(`^(?i:[a-z\x{00A1}-\x{10FFFF}0-9-]+)$`)

// validHost is isURL's host check: an IP address, or a host name whose
// labels are not empty, at most 63 characters, without underscores or
// leading and trailing hyphens, ending in a top-level domain when
// requireTLD.
func validHost(host string, requireTLD bool) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	labels := strings.Split(host, ".")
	if requireTLD && (len(labels) < 2 || !tldPattern.MatchString(labels[len(labels)-1])) {
		return false
	}
	for _, l := range labels {
		if len([]rune(l)) > 63 || !labelPattern.MatchString(l) || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") {
			return false
		}
	}
	return true
}

// validPort is isURL's port check: none, or 1 to 65535.
func validPort(port string) bool {
	if port == "" {
		return true
	}
	n, err := strconv.Atoi(port)
	return err == nil && n > 0 && n <= 65535
}

// isJSSpace is JavaScript's \s, which Sequelize's notEmpty and validator's
// isURL test for.
func isJSSpace(r rune) bool { return unicode.IsSpace(r) || r == 0xFEFF }

func (h *handlers) create(r *service.Request, b api.Body) error {
	in, err := h.readInput(b)
	if err != nil {
		return err
	}
	if !policy.CanCreateWebhookSubscription(r.Actor) {
		return api.AuthorizationError()
	}
	rec, err := records.NewIn(r.E.App, Subscriptions)
	if err != nil {
		return err
	}
	rec.Load(map[string]any{
		"name":        in.name,
		"url":         in.url,
		"events":      in.events,
		"enabled":     true,
		"createdById": r.Actor.ID(),
		"teamId":      r.Actor.TeamID(),
	})
	if in.secret != nil {
		if err := h.setSecret(rec, *in.secret); err != nil {
			return err
		}
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		// checkLimit. The count and the insert share SQLite's single write
		// transaction, so concurrent creations cannot both pass.
		n, err := tx.CountRecords(Subscriptions, teamScope(r.Actor.TeamID()))
		if err != nil {
			return err
		}
		if n >= maxSubscriptions {
			return api.ValidationError("You have reached the limit of %d webhooks", maxSubscriptions)
		}
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), rec)
	})
	if err != nil {
		return err
	}
	return h.respond(r, rec)
}

func (h *handlers) update(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	in, err := h.readInput(b)
	if err != nil {
		return err
	}
	var rec *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if rec, err = load(r, tx, id); err != nil {
			return err
		}
		rec.Set("name", in.name)
		rec.Set("url", in.url)
		rec.Set("events", in.events)
		rec.Set("enabled", true)
		if in.secret != nil {
			if err := h.setSecret(rec, *in.secret); err != nil {
				return err
			}
		}
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Data: map[string]any{"name": in.name}}), rec)
	})
	if err != nil {
		return err
	}
	return h.respond(r, rec)
}

func (h *handlers) delete(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		rec, err := load(r, tx, id)
		if err != nil {
			return err
		}
		rec.Set("deletedAt", types.NowDateTime())
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{
			Name: "delete", Data: map[string]any{"name": rec.GetString("name")},
		}), rec)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// teamScope is a team's subscriptions that are not deleted.
func teamScope(teamID string) dbx.Expression {
	return dbx.HashExp{"teamId": teamID, "deletedAt": ""}
}

// load finds a subscription that is not deleted and that the actor may
// change.
func load(r *service.Request, app core.App, id string) (*core.Record, error) {
	rec, err := records.FindByPk(app, Subscriptions, id, false)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, api.NotFoundError()
	}
	if !policy.CanWebhookSubscription(r.Actor, rec) {
		return nil, api.AuthorizationError()
	}
	return rec, nil
}

// setSecret stores the signing secret encrypted, or clears it when empty.
func (h *handlers) setSecret(rec *core.Record, secret string) error {
	if secret == "" {
		rec.Set("secret", "")
		return nil
	}
	enc, err := vault.Encrypt(h.deps.SecretKey, secret)
	if err != nil {
		return err
	}
	rec.Set("secret", enc)
	return nil
}

func (h *handlers) respond(r *service.Request, rec *core.Record) error {
	data, err := presentSubscriptions(r.E.App, h.deps.SecretKey, []*core.Record{rec}, r.Actor.User)
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"data": data[0]})
}

// presentSubscriptions is presentWebhookSubscription, with each
// subscription's creator. known are users already loaded, such as the
// actor, which need no query.
func presentSubscriptions(app core.App, secretKey string, subs []*core.Record, known ...*core.Record) ([]map[string]any, error) {
	var ids []string
	for _, s := range subs {
		if !slices.ContainsFunc(known, func(u *core.Record) bool { return u != nil && u.Id == s.GetString("createdById") }) {
			ids = append(ids, s.GetString("createdById"))
		}
	}
	creators, err := present.ByID(app, "users", ids)
	if err != nil {
		return nil, err
	}
	for _, u := range known {
		if u != nil {
			creators[u.Id] = u
		}
	}
	out := make([]map[string]any, len(subs))
	for i, s := range subs {
		secret, err := Secret(secretKey, s)
		if err != nil {
			return nil, err
		}
		m := map[string]any{
			"id":          s.Id,
			"name":        s.GetString("name"),
			"url":         s.GetString("url"),
			"secret":      present.Nullable(secret),
			"events":      present.JSON(s, "events"),
			"enabled":     s.GetBool("enabled"),
			"createdById": s.GetString("createdById"),
			"createdAt":   present.Time(s.GetDateTime("createdAt")),
			"updatedAt":   present.Time(s.GetDateTime("updatedAt")),
		}

		// The createdBy include leaves out deleted users, as User is paranoid.
		if u := creators[s.GetString("createdById")]; u != nil && u.GetDateTime("deletedAt").IsZero() {
			m["createdBy"] = present.User(u)
		}
		out[i] = m
	}
	return out, nil
}

// Secret decrypts a subscription's signing secret, "" when it has none.
func Secret(secretKey string, s *core.Record) (string, error) {
	stored := s.GetString("secret")
	if stored == "" {
		return "", nil
	}
	var secret string
	err := vault.Decrypt(secretKey, stored, &secret)
	return secret, err
}
