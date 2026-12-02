package notifications

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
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
	eventType, err := readEventType(b)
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
	total, err := count(r.E.App, cond)
	if err != nil {
		return err
	}
	unseen, err := count(r.E.App, dbx.And(cond, isSet("viewedAt", false)))
	if err != nil {
		return err
	}
	presented, err := r.Present.Notifications(r.Ctx, r.Actor, ns)
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"pagination": page.Page(total),
		"data":       map[string]any{"notifications": presented, "unseen": unseen},
	})
}

func count(app core.App, cond dbx.Expression) (int, error) {
	var n int
	err := app.DB().Select("count(*)").From(notificationsName).Where(cond).Row(&n)
	return n, err
}

// isSet is "field IS NOT NULL" when set, otherwise "field IS NULL". Dates
// that are NULL in Outline are empty strings here.
func isSet(field string, set bool) dbx.Expression {
	if set {
		return dbx.NewExp("[[" + field + "]] != ''")
	}
	return dbx.HashExp{field: ""}
}

// readEventType reads the optional eventType, a NotificationEventType.
func readEventType(b api.Body) (string, error) {
	if !b.Set("eventType") {
		return "", nil
	}
	v, _, err := b.OneOf("eventType", EventTypes...)
	return v, err
}

// --- notifications.update and update_all -------------------------------------

// dateChange is a nullish date in a request body: not sent, null, or a date.
type dateChange struct {
	sent  bool
	value types.DateTime // zero when null
}

// readDate reads a z.coerce.date().nullish() key: an ISO date string or a
// timestamp in milliseconds.
func readDate(b api.Body, key string) (dateChange, error) {
	if !b.Has(key) {
		return dateChange{}, nil
	}
	if b.IsNull(key) {
		return dateChange{sent: true}, nil
	}
	var raw any
	_ = json.Unmarshal(b[key], &raw)
	var dt types.DateTime
	var err error
	switch v := raw.(type) {
	case string:
		dt, err = types.ParseDateTime(v)
	case float64:
		dt, err = types.ParseDateTime(time.UnixMilli(int64(v)))
	default:
		err = fmt.Errorf("not a date")
	}
	if err != nil || dt.IsZero() {
		return dateChange{}, api.ValidationError("%s: Invalid input: expected date, received Date", key)
	}
	return dateChange{sent: true, value: dt}, nil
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
		return saveIfChanged(r.Audited(reqctx.EventOptions{}), tx, n)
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

// saveIfChanged saves rec unless nothing changed: Sequelize's save neither
// writes nor audits an unchanged model.
func saveIfChanged(ctx context.Context, app core.App, rec *core.Record) error {
	if !records.Changed(rec) {
		return nil
	}
	return app.SaveWithContext(ctx, rec)
}

func (h *handlers) updateAll(r *service.Request, b api.Body) error {
	viewedAt, archivedAt, err := readDates(b)
	if err != nil {
		return err
	}

	// Only notifications the change applies to: marking as viewed updates
	// the unviewed ones, and marking as unviewed (null) the viewed ones.
	conds := []dbx.Expression{dbx.HashExp{"teamId": r.Actor.TeamID(), "userId": r.Actor.ID()}}
	if viewedAt.sent {
		conds = append(conds, isSet("viewedAt", viewedAt.value.IsZero()))
	}
	if archivedAt.sent {
		conds = append(conds, isSet("archivedAt", archivedAt.value.IsZero()))
	}

	total := 0
	if viewedAt.sent || archivedAt.sent {
		ctx := r.Audited(reqctx.EventOptions{})
		err = r.E.App.RunInTransaction(func(tx core.App) error {
			var ns []*core.Record
			if err := tx.RecordQuery(notificationsName).AndWhere(dbx.And(conds...)).All(&ns); err != nil {
				return err
			}
			for _, n := range ns {
				viewedAt.apply(n, "viewedAt")
				archivedAt.apply(n, "archivedAt")
				if err := saveIfChanged(ctx, tx, n); err != nil {
					return err
				}
			}
			total = len(ns)
			return nil
		})
		if err != nil {
			return err
		}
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
	b, err := api.ReadBody(e)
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
		return p, api.ValidationError("eventType: must be one of %s", EventTypes)
	}
	return p, nil
}

// unsubscribe turns off the event type for the user when the token is
// valid, and returns the user, or nil when it is not.
func (h *handlers) unsubscribe(e *core.RequestEvent) (*core.Record, error) {
	p, err := readUnsubscribe(e)
	if err != nil {
		return nil, err
	}
	if p.eventType == "" || !safeEqual(UnsubscribeToken(h.deps.SecretKey, p.userID, p.eventType), p.token) {
		return nil, nil
	}
	var user *core.Record
	err = e.App.RunInTransaction(func(tx core.App) error {
		if user, err = tx.FindRecordById("users", p.userID); err != nil {
			return api.NotFoundError()
		}
		settings := map[string]any{}
		_ = user.UnmarshalJSONField("notificationSettings", &settings)
		if settings == nil {
			settings = map[string]any{}
		}
		settings[p.eventType] = false
		user.Set("notificationSettings", settings)
		return tx.Save(user)
	})
	return user, err
}

// unsubscribeLink is GET notifications.unsubscribe, the link in an email's
// footer.
func (h *handlers) unsubscribeLink(e *core.RequestEvent) error {
	if followOnClient(e) {
		return nil
	}
	user, err := h.unsubscribe(e)
	if err != nil {
		return err
	}
	if user == nil {
		return e.Redirect(http.StatusFound, h.baseURL(e)+"?notice=invalid-auth")
	}
	teamURL, err := h.teamURL(e, user)
	if err != nil {
		return err
	}
	return e.Redirect(http.StatusFound, teamURL+"/settings/notifications?success")
}

// unsubscribeOneClick is POST notifications.unsubscribe, the RFC 8058
// one-click unsubscribe of the List-Unsubscribe header.
func (h *handlers) unsubscribeOneClick(e *core.RequestEvent) error {
	user, err := h.unsubscribe(e)
	if err != nil {
		return err
	}
	if user == nil {
		return api.AuthenticationError("Invalid unsubscribe token")
	}
	return e.JSON(http.StatusOK, map[string]any{"success": true})
}

// pixel is notifications.pixel, an image in notification emails that marks
// the notification as viewed.
func (h *handlers) pixel(e *core.RequestEvent) error {
	q := e.Request.URL.Query()
	id, ok := urls.CanonicalUUID(q.Get("id"))
	if !ok {
		return api.ValidationError("id: Invalid UUID")
	}
	token := q.Get("token")
	if token == "" {
		return api.ValidationError("token: Invalid input: expected string, received undefined")
	}
	err := e.App.RunInTransaction(func(tx core.App) error {
		n, err := tx.FindRecordById(notificationsName, id)
		if err != nil {
			return api.NotFoundError()
		}
		if !safeEqual(token, PixelToken(h.deps.SecretKey, n.Id)) {
			return api.AuthenticationError("Authentication required")
		}
		if !n.GetDateTime("viewedAt").IsZero() {
			return nil
		}
		user, err := tx.FindRecordById("users", n.GetString("userId"))
		if err != nil || !user.GetDateTime("deletedAt").IsZero() {
			return nil
		}
		n.Set("viewedAt", types.NowDateTime())
		return tx.SaveWithContext(linkContext(e, user, ""), n)
	})
	if err != nil {
		return err
	}
	return e.Blob(http.StatusOK, "image/gif", pixel)
}
