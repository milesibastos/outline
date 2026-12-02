package shares

import (
	"cmp"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/ozzo-validation/v4/is"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file ports shares.subscribe, shares.confirmSubscription and
// shares.unsubscribe with the ShareSubscription model and
// ShareSubscriptionHelper: people reading a public share ask for an email
// when a document of it changes.

const subscriptionsName = "share_subscriptions"

const (
	// maxSubscriptionsPerIP is ShareSubscription.maxSubscriptionsPerIP: the
	// distinct addresses one IP may subscribe.
	maxSubscriptionsPerIP = 3

	// minResendInterval is ShareSubscription.minResendInterval.
	minResendInterval = time.Hour

	// confirmTokenTTL is how long a confirmation link works after the
	// subscription last changed (isTokenExpired).
	confirmTokenTTL = 24 * time.Hour
)

// The notices the links redirect with (QueryNotices).
const (
	noticeInvalidAuth  = "invalid-auth"
	noticeExpiredToken = "expired-token"
	noticeSubscribed   = "subscribed"
	noticeUnsubscribed = "unsubscribed"
)

// emailFingerprint is ShareSubscription.normalizeEmailFingerprint: the
// sha256 of the address lowercased, without a +alias, with googlemail.com
// as gmail.com and, for Gmail, without dots in the local part.
func emailFingerprint(email string) string {
	normalized := strings.TrimSpace(strings.ToLower(strings.ReplaceAll(email, "\x00", "")))
	if parts := strings.Split(normalized, "@"); len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
		local, domain := strings.Split(parts[0], "+")[0], parts[1]
		if domain == "googlemail.com" {
			domain = "gmail.com"
		}
		if domain == "gmail.com" {
			local = strings.ReplaceAll(local, ".", "")
		}
		normalized = local + "@" + domain
	}
	return security.SHA256(normalized)
}

// subscriptionToken is generateConfirmToken ("confirm") and
// generateUnsubscribeToken ("unsubscribe"): an HMAC of the share and the
// address keyed by the subscription's own secret.
func subscriptionToken(sub *core.Record, purpose string) string {
	return security.HS256(sub.GetString("shareId")+":"+sub.GetString("email")+":"+purpose, sub.GetString("secret"))
}

// confirmURL is ShareSubscriptionHelper.confirmUrl.
func confirmURL(cfg auth.Config, sub *core.Record) string {
	q := url.Values{"id": {sub.Id}, "token": {subscriptionToken(sub, "confirm")}}
	return cfg.URL + "/api/shares.confirmSubscription?" + q.Encode()
}

// canResendConfirmation is ShareSubscription.canResendConfirmation: the
// wait before another confirmation email doubles as the subscription ages.
func canResendConfirmation(sub *core.Record, now time.Time) bool {
	age := now.Sub(sub.GetDateTime("createdAt").Time())
	sinceLastSend := now.Sub(sub.GetDateTime("updatedAt").Time())
	return sinceLastSend >= max(age/2, minResendInterval)
}

// checkIPLimit is the checkIPLimit hook of ShareSubscription: an address
// may subscribe at most maxSubscriptionsPerIP distinct addresses. Writes
// are serialized, so the count cannot race.
func checkIPLimit(e *core.RecordEvent) error {
	if ip := e.Record.GetString("ipAddress"); ip != "" {
		var count int
		err := e.App.DB().NewQuery(`SELECT COUNT(*) FROM (
			SELECT DISTINCT [[emailFingerprint]] FROM {{` + subscriptionsName + `}} WHERE [[ipAddress]] = {:ip} LIMIT {:max})`).
			Bind(dbx.Params{"ip": ip, "max": maxSubscriptionsPerIP}).Row(&count)
		if err != nil {
			return err
		}
		if count >= maxSubscriptionsPerIP {
			return api.ValidationError("You have reached the limit of subscriptions")
		}
	}
	return e.Next()
}

// --- shares.subscribe ------------------------------------------------------

func (h *handlers) subscribe(r *service.Request, b api.Body) error {
	shareID, err := readShareID(b, "shareId", false)
	if err != nil {
		return err
	}
	documentID, err := b.UUID("documentId")
	if err != nil {
		return err
	}
	email, err := b.String("email")
	if err != nil {
		return err
	}
	if email == "" || is.EmailFormat.Validate(email) != nil {
		return api.ValidationError("email: Invalid email address")
	}
	if !mail.Enabled(r.E.App) {
		return api.InvalidRequestError("Email is not configured")
	}
	team, err := requestTeam(r.E, h.deps.Auth)
	if err != nil {
		return err
	}
	ps, err := loadPublic(r.E.App, shareID, "", documentID, teamID(team))
	if err != nil {
		return err
	}
	if !ps.share.GetBool("allowSubscriptions") {
		return api.InvalidRequestError("Subscriptions are not enabled for this share")
	}

	fingerprint := emailFingerprint(email)
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		sub := &core.Record{}
		err := tx.RecordQuery(subscriptionsName).
			AndWhere(dbx.HashExp{"shareId": ps.share.Id, "documentId": documentID, "emailFingerprint": fingerprint}).
			Limit(1).One(sub)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			col, err := tx.FindCachedCollectionByNameOrId(subscriptionsName)
			if err != nil {
				return err
			}
			sub = records.New(col)
			sub.Set("shareId", ps.share.Id)
			sub.Set("documentId", documentID)
			sub.Set("emailFingerprint", fingerprint)
			sub.Set("ipAddress", r.E.RealIP())
		case err != nil:
			return err
		case !sub.GetDateTime("unsubscribedAt").IsZero():
			// Subscribe again, with a new confirmation.
			sub.Set("unsubscribedAt", "")
			sub.Set("confirmedAt", "")
			sub.Set("lastNotifiedAt", "")
		case !sub.GetDateTime("confirmedAt").IsZero(), !canResendConfirmation(sub, time.Now()):
			// Already subscribed, or confirmation was sent recently: don't
			// say which, and don't mail again.
			return nil
		}

		// A new secret, so earlier links stop working.
		sub.Set("secret", security.RandomString(32))
		sub.Set("email", email)
		if err := tx.Save(sub); err != nil {
			return err
		}
		var teamName string
		if branding, _ := policy.TeamPreference(ps.team, "publicBranding").(bool); branding {
			teamName = ps.team.GetString("name")
		}
		return mail.Schedule(tx, &mail.ShareSubscriptionConfirmEmail{
			Recipient:     mail.Recipient{To: email},
			DocumentTitle: content.DisplayTitle(ps.document),
			ConfirmURL:    confirmURL(h.deps.Auth, sub),
			TeamName:      teamName,
		})
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// --- shares.confirmSubscription --------------------------------------------

// subscriptionLink reads the id and token of a link from a share
// subscription email, which are in the query string.
func subscriptionLink(e *core.RequestEvent) (id, token string, err error) {
	if id, err = api.QueryUUID(e, "id"); err != nil {
		return "", "", err
	}
	token, err = api.QueryString(e, "token")
	return id, token, err
}

// findRecord is findByPk: the record with id, or nil when there is none.
// Other errors are returned, so a failing database is not taken for a bad
// link.
func findRecord(app core.App, collection, id string) (*core.Record, error) {
	rec, err := app.FindRecordById(collection, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

// confirmSubscription is the link of the confirmation email: it confirms the
// subscription and sends the reader back to the share.
func (h *handlers) confirmSubscription(e *core.RequestEvent) error {
	id, token, err := subscriptionLink(e)
	if err != nil {
		return err
	}
	if answered, err := auth.FollowOnClient(h.deps.Auth, e); answered {
		return err
	}
	var sub, share *core.Record
	notice := noticeInvalidAuth
	err = e.App.RunInTransaction(func(tx core.App) error {
		sub, share, notice, err = confirm(tx, id, token)
		return err
	})
	if err != nil {
		return err
	}
	back := auth.BaseURL(h.deps.Auth, e)
	if notice == noticeSubscribed {
		back = cmp.Or(h.subscriptionURL(e.App, share, sub.GetString("documentId")), back)
	}
	return e.Redirect(http.StatusFound, back+"?notice="+notice)
}

// confirm confirms the subscription when the token is valid and returns it
// with its share and the notice to show.
func confirm(tx core.App, id, token string) (sub, share *core.Record, notice string, err error) {
	sub, err = findRecord(tx, subscriptionsName, id)
	if err != nil {
		return nil, nil, "", err
	}
	if sub == nil || !sub.GetDateTime("unsubscribedAt").IsZero() || !security.Equal(token, subscriptionToken(sub, "confirm")) {
		return nil, nil, noticeInvalidAuth, nil
	}
	share, err = findRecord(tx, sharesName, sub.GetString("shareId"))
	if err != nil {
		return nil, nil, "", err
	}
	if share == nil || !share.GetBool("allowSubscriptions") {
		return nil, nil, noticeInvalidAuth, nil
	}
	if sub.GetDateTime("confirmedAt").IsZero() && sub.GetDateTime("updatedAt").Time().Before(time.Now().Add(-confirmTokenTTL)) {
		return nil, nil, noticeExpiredToken, nil
	}
	sub.Set("confirmedAt", types.NowDateTime())
	if err := tx.Save(sub); err != nil {
		return nil, nil, "", err
	}
	return sub, share, noticeSubscribed, nil
}

// subscriptionURL is the share's canonical URL, with the path of the
// subscribed document when it is a child of the shared one. It is "" when
// the share's workspace is gone.
func (h *handlers) subscriptionURL(app core.App, share *core.Record, documentID string) string {
	team, err := liveRecord(app, "teams", share.GetString("teamId"))
	if err != nil || team == nil {
		return ""
	}
	u := auth.ShareURL(h.deps.Auth, team, share)
	if documentID != "" && documentID != share.GetString("documentId") {
		if doc, err := findDocument(app, documentID); err == nil && doc != nil {
			u = strings.TrimSuffix(u, "/") + urls.DocumentPath(doc.GetString("title"), doc.GetString("urlId"))
		}
	}
	return u
}

// --- shares.unsubscribe ----------------------------------------------------

// unsubscribe marks the subscription unsubscribed when the token is valid,
// and returns it, or nil.
func unsubscribe(app core.App, id, token string) (*core.Record, error) {
	sub, err := findRecord(app, subscriptionsName, id)
	if err != nil || sub == nil || !security.Equal(token, subscriptionToken(sub, "unsubscribe")) {
		return nil, err
	}
	sub.Set("unsubscribedAt", types.NowDateTime())
	return sub, app.Save(sub)
}

// unsubscribeLink is GET shares.unsubscribe, the link in a share update
// email.
func (h *handlers) unsubscribeLink(e *core.RequestEvent) error {
	id, token, err := subscriptionLink(e)
	if err != nil {
		return err
	}
	if answered, err := auth.FollowOnClient(h.deps.Auth, e); answered {
		return err
	}
	sub, err := unsubscribe(e.App, id, token)
	if err != nil {
		return err
	}
	back, notice := auth.BaseURL(h.deps.Auth, e), noticeInvalidAuth
	if sub != nil {
		notice = noticeUnsubscribed
		if share, err := e.App.FindRecordById(sharesName, sub.GetString("shareId")); err == nil {
			back = cmp.Or(h.subscriptionURL(e.App, share, ""), back)
		}
	}
	return e.Redirect(http.StatusFound, back+"?notice="+notice)
}

// unsubscribeOneClick is POST shares.unsubscribe, the RFC 8058 one-click
// unsubscribe of the List-Unsubscribe header, with the link's query string.
func (h *handlers) unsubscribeOneClick(e *core.RequestEvent) error {
	id, token, err := subscriptionLink(e)
	if err != nil {
		return err
	}
	sub, err := unsubscribe(e.App, id, token)
	if err != nil {
		return err
	}
	if sub == nil {
		return api.AuthenticationError("Invalid unsubscribe token")
	}
	return api.OK(e, map[string]any{"success": true})
}
