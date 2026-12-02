package notifications

import (
	"encoding/base64"
	"encoding/json"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// pixel is a transparent 1x1 GIF.
var pixel, _ = base64.StdEncoding.DecodeString("R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7")

// --- notifications.list ------------------------------------------------------

func (h *handlers) list(r *service.Request, b api.Body) error {
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	eventType, _, err := b.OneOf("eventType", EventTypes...)
	if err != nil {
		return err
	}
	archived, _, err := api.Get[*bool](b, "archived")
	if err != nil {
		return api.ValidationError("archived: Invalid input: expected boolean")
	}

	where := dbx.HashExp{"teamId": r.Actor.TeamID(), "userId": r.Actor.ID()}
	if eventType != "" {
		where["event"] = eventType
	}
	conds := []dbx.Expression{where}
	if archived != nil {
		conds = append(conds, isSet("archivedAt", *archived))
	}
	cond := dbx.And(conds...)

	var ns []*core.Record
	err = r.E.App.RecordQuery(notificationsName).AndWhere(cond).
		OrderBy("[[createdAt]] DESC", "[[id]] DESC").
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).All(&ns)
	if err != nil {
		return err
	}

	// Both counts in one scan.
	var counts struct {
		Total  int `db:"total"`
		Unseen int `db:"unseen"`
	}
	err = r.E.App.DB().Select("count(*) AS total", "coalesce(sum([[viewedAt]] = ''), 0) AS unseen").
		From(notificationsName).Where(cond).One(&counts)
	if err != nil {
		return err
	}
	presented, err := r.Present.Notifications(r.Ctx, r.Actor, ns)
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"pagination": page.Page(counts.Total),
		"data":       map[string]any{"notifications": presented, "unseen": counts.Unseen},
	})
}

// isSet is "field IS NOT NULL" when set, otherwise "field IS NULL". Dates
// that are NULL in Outline are empty strings here.
func isSet(field string, set bool) dbx.Expression {
	if set {
		return dbx.NewExp("[[" + field + "]] != ''")
	}
	return dbx.HashExp{field: ""}
}

// --- notifications.update and update_all -------------------------------------

// dateChange is a nullish date in a request body: not sent, null, or a date.
type dateChange struct {
	sent  bool
	value types.DateTime // zero when null
}

// readDate reads a z.coerce.date().nullish() key.
func readDate(b api.Body, key string) (dateChange, error) {
	t, ok, err := b.Date(key)
	if err != nil {
		return dateChange{}, err
	}
	if !ok {
		return dateChange{sent: b.Has(key)}, nil
	}
	dt, err := types.ParseDateTime(t)
	return dateChange{sent: true, value: dt}, err
}

// apply sets the field to the change (fill skips keys that were not sent).
func (c dateChange) apply(rec *core.Record, field string) {
	if c.sent {
		rec.Set(field, c.value)
	}
}

func readDates(b api.Body) (viewedAt, archivedAt dateChange, err error) {
	if viewedAt, err = readDate(b, "viewedAt"); err != nil {
		return
	}
	archivedAt, err = readDate(b, "archivedAt")
	return
}

func (h *handlers) update(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	viewedAt, archivedAt, err := readDates(b)
	if err != nil {
		return err
	}
	var n *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if n, err = tx.FindRecordById(notificationsName, id); err != nil {
			return api.NotFoundError()
		}
		if !policy.CanNotification(r.Actor, n) {
			return api.AuthorizationError()
		}
		viewedAt.apply(n, "viewedAt")
		archivedAt.apply(n, "archivedAt")

		// Like Sequelize's save, an unchanged notification is neither
		// written nor audited.
		if !records.Changed(n) {
			return nil
		}

		// Only dates change, so the relations need no validation.
		return tx.SaveNoValidateWithContext(r.Audited(reqctx.EventOptions{}), n)
	})
	if err != nil {
		return err
	}
	presented, err := r.Present.Notifications(r.Ctx, r.Actor, []*core.Record{n})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"data":     presented[0],
		"policies": []policy.Policy{policy.NotificationPolicy(r.Actor, n)},
	})
}

// updateAllBatch is findAllInBatches' default batch size.
const updateAllBatch = 10

func (h *handlers) updateAll(r *service.Request, b api.Body) error {
	viewedAt, archivedAt, err := readDates(b)
	if err != nil {
		return err
	}
	total := 0
	if !viewedAt.sent && !archivedAt.sent {
		return api.OK(r.E, map[string]any{"success": true, "data": map[string]any{"total": total}})
	}

	// Only notifications the change applies to: marking as viewed updates
	// the unviewed ones, and marking as unviewed (null) the viewed ones. So
	// each saved notification leaves the selection, and the same query
	// reads the next batch.
	conds := []dbx.Expression{dbx.HashExp{"teamId": r.Actor.TeamID(), "userId": r.Actor.ID()}}
	if viewedAt.sent {
		conds = append(conds, isSet("viewedAt", viewedAt.value.IsZero()))
	}
	if archivedAt.sent {
		conds = append(conds, isSet("archivedAt", archivedAt.value.IsZero()))
	}
	ctx := r.Audited(reqctx.EventOptions{})
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		for {
			var ns []*core.Record
			err := tx.RecordQuery(notificationsName).AndWhere(dbx.And(conds...)).
				OrderBy("[[id]] ASC").Limit(updateAllBatch).All(&ns)
			if err != nil || len(ns) == 0 {
				return err
			}
			for _, n := range ns {
				viewedAt.apply(n, "viewedAt")
				archivedAt.apply(n, "archivedAt")
				if err := tx.SaveNoValidateWithContext(ctx, n); err != nil {
					return err
				}
			}
			total += len(ns)
		}
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true, "data": map[string]any{"total": total}})
}

// --- links from emails -------------------------------------------------------

// unsubscribeParams are notifications.unsubscribe's parameters, read from
// the body first, then from the query string.
type unsubscribeParams struct {
	userID, eventType, token string
}

func readUnsubscribe(e *core.RequestEvent) (unsubscribeParams, error) {
	b, err := readLinkBody(e)
	if err != nil {
		return unsubscribeParams{}, err
	}
	q := e.Request.URL.Query()
	param := func(key string) string {
		if v, _, _ := api.Get[string](b, key); v != "" && e.Request.Method != http.MethodGet {
			return v
		}
		return q.Get(key)
	}
	p := unsubscribeParams{userID: param("userId"), eventType: param("eventType"), token: param("token")}
	if p.userID == "" {
		return p, api.ValidationError("userId is required")
	}
	if _, ok := urls.CanonicalUUID(p.userID); !ok {
		return p, api.ValidationError("userId: Invalid UUID")
	}
	if p.eventType != "" && !slices.Contains(EventTypes, p.eventType) {
		return p, api.ValidationError("eventType: must be one of %s", strings.Join(EventTypes, ", "))
	}
	return p, nil
}

// maxLinkFormMemory bounds a multipart body of a link, which carries only
// "List-Unsubscribe=One-Click" and the link's parameters.
const maxLinkFormMemory = 1 << 20

// readLinkBody is api.ReadBody that also reads multipart/form-data, which
// RFC 8058 allows mail clients to post one-click unsubscribes with (the
// Node server's koa-body parses multipart bodies).
func readLinkBody(e *core.RequestEvent) (api.Body, error) {
	if t, _, _ := mime.ParseMediaType(e.Request.Header.Get("Content-Type")); t != "multipart/form-data" {
		return api.ReadBody(e)
	}
	if err := e.Request.ParseMultipartForm(maxLinkFormMemory); err != nil {
		return nil, api.InvalidRequestError("invalid form body")
	}
	b := api.Body{}
	for k, v := range e.Request.MultipartForm.Value {
		if len(v) == 0 {
			continue
		}
		raw, err := json.Marshal(v[0])
		if err != nil {
			return nil, api.InvalidRequestError("invalid form body")
		}
		b[k] = raw
	}
	return b, nil
}

// unsubscribe turns off the event type for the user when the token is
// valid, and returns the user's workspace, or nil when it is not.
func (h *handlers) unsubscribe(e *core.RequestEvent, p unsubscribeParams) (*core.Record, error) {
	if p.eventType == "" || !h.validToken(p.token, urls.UnsubscribeToken(h.deps.SecretKey, p.userID, p.eventType)) {
		return nil, nil
	}
	var team *core.Record
	err := e.App.RunInTransaction(func(tx core.App) error {
		user, t, err := findLinkUser(tx, p.userID)
		if err != nil {
			return err
		}
		team = t
		var settings map[string]any
		_ = user.UnmarshalJSONField("notificationSettings", &settings)
		if settings == nil {
			settings = map[string]any{}
		}
		settings[p.eventType] = false
		user.Set("notificationSettings", settings)
		return tx.Save(user)
	})
	return team, err
}

// unsubscribeLink is GET notifications.unsubscribe, the link in an email's
// footer. Its parameters are validated before the page that follows it, as
// in the Node server.
func (h *handlers) unsubscribeLink(e *core.RequestEvent) error {
	p, err := readUnsubscribe(e)
	if err != nil {
		return err
	}
	if answered, err := auth.FollowOnClient(h.deps.Auth, e); answered {
		return err
	}
	team, err := h.unsubscribe(e, p)
	if err != nil {
		return err
	}
	if team == nil {
		return e.Redirect(http.StatusFound, auth.BaseURL(h.deps.Auth, e)+"?notice=invalid-auth")
	}
	return e.Redirect(http.StatusFound, auth.TeamBaseURL(e, h.deps.Auth, team)+"/settings/notifications?success")
}

// unsubscribeOneClick is POST notifications.unsubscribe, the RFC 8058
// one-click unsubscribe of the List-Unsubscribe header.
func (h *handlers) unsubscribeOneClick(e *core.RequestEvent) error {
	p, err := readUnsubscribe(e)
	if err != nil {
		return err
	}
	team, err := h.unsubscribe(e, p)
	if err != nil {
		return err
	}
	if team == nil {
		return api.AuthenticationError("Invalid unsubscribe token")
	}
	return api.OK(e, map[string]any{"success": true})
}

// pixel is notifications.pixel, an image in notification emails that marks
// the notification as viewed.
func (h *handlers) pixel(e *core.RequestEvent) error {
	id, err := api.QueryUUID(e, "id")
	if err != nil {
		return err
	}
	token, err := api.QueryString(e, "token")
	if err != nil {
		return err
	}

	// Reads stay off the writer: most loads of the image change nothing.
	n, err := e.App.FindRecordById(notificationsName, id)
	if err != nil {
		return api.NotFoundError()
	}
	if !h.validToken(token, urls.PixelToken(h.deps.SecretKey, n.Id)) {
		return api.AuthenticationError("Authentication required")
	}
	if n.GetDateTime("viewedAt").IsZero() {
		err = e.App.RunInTransaction(func(tx core.App) error {
			// Read again in the transaction, which SQLite serializes with
			// other writers, so concurrent loads of the image mark the
			// notification viewed, and audit it, once (the Node server
			// locks the row).
			n, err := tx.FindRecordById(notificationsName, id)
			if err != nil {
				return api.NotFoundError()
			}
			if !n.GetDateTime("viewedAt").IsZero() {
				return nil
			}
			user, err := tx.FindRecordById("users", n.GetString("userId"))
			if err != nil || !user.GetDateTime("deletedAt").IsZero() {
				return nil
			}
			n.Set("viewedAt", types.NowDateTime())
			return tx.SaveNoValidateWithContext(linkContext(e, user, ""), n)
		})
		if err != nil {
			return err
		}
	}
	return e.Blob(http.StatusOK, "image/gif", pixel)
}
