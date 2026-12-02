package shares

import (
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/oauth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// slugRe is UrlHelper.SHARE_URL_SLUG_REGEX, the form of a share's urlId.
var slugRe = regexp.MustCompile(`^[0-9a-z-]+$`)

// ShareValidation.
const (
	maxTitleLength   = 255
	maxIconURLLength = 4096
)

// settingFlags are the boolean settings create and update take.
var settingFlags = []string{"allowIndexing", "allowSubscriptions", "showLastUpdated", "showTOC"}

// readSettings reads the settings create and update share: the flags,
// expiresAt and urlId, as the record values to set. nullable is whether
// urlId may be null (update's nullish()).
func readSettings(b api.Body, nullable bool) (map[string]any, error) {
	set := map[string]any{}
	for _, key := range settingFlags {
		v, ok, err := api.Get[bool](b, key)
		if err != nil {
			return nil, err
		}
		if ok {
			set[key] = v
		}
	}
	if b.Has("expiresAt") {
		at, ok, err := b.Date("expiresAt")
		if err != nil {
			return nil, err
		}
		set["expiresAt"] = ""
		if ok {
			set["expiresAt"] = at
		}
	}
	if b.Has("urlId") {
		if b.IsNull("urlId") && !nullable {
			return nil, api.ValidationError("urlId: Invalid input: expected string, received null")
		}
		urlID, err := b.String("urlId")
		if err != nil {
			return nil, err
		}
		if !b.IsNull("urlId") && !slugRe.MatchString(urlID) {
			return nil, api.ValidationError("urlId: must contain only alphanumeric and dashes")
		}
		set["urlId"] = urlID
	}
	return set, nil
}

// readTarget reads the collectionId or documentId a share is for: exactly
// one of them.
func readTarget(b api.Body) (collectionID, documentID string, err error) {
	read := func(key string) (string, error) {
		if !b.Has(key) {
			return "", nil
		}
		return b.ID(key)
	}
	if collectionID, err = read("collectionId"); err != nil {
		return "", "", err
	}
	if documentID, err = read("documentId"); err != nil {
		return "", "", err
	}
	switch {
	case collectionID == "" && documentID == "":
		return "", "", api.ValidationError("body: one of collectionId or documentId is required")
	case collectionID != "" && documentID != "":
		return "", "", api.ValidationError("body: only one of collectionId or documentId may be provided")
	}
	return collectionID, documentID, nil
}

// --- shares.create ---------------------------------------------------------

func (h *handlers) create(r *service.Request, b api.Body) error {
	collectionID, documentID, err := readTarget(b)
	if err != nil {
		return err
	}
	published, err := b.Bool("published", false)
	if err != nil {
		return err
	}
	includeChildren, err := b.Bool("includeChildDocuments", false)
	if err != nil {
		return err
	}
	settings, err := readSettings(b, false)
	if err != nil {
		return err
	}
	if !r.Actor.CanTeam("createShare", h.deps.Auth.CloudHosted) {
		return api.AuthorizationError()
	}

	var s *share
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		target := &policy.Share{}
		if collectionID != "" {
			if target.Collection, err = collections.Load(r, tx, collectionID, "read", true); err != nil {
				return err
			}
		}
		if documentID != "" {
			if target.Document, err = h.loadDocument(r, tx, documentID); err != nil {
				return err
			}
			if !policy.CanDocument(r.Actor, "read", target.Document) {
				return api.AuthorizationError()
			}
		}

		colID, docID := targetIDs(target)
		rec, err := findShare(tx, dbx.HashExp{
			"outlineCollectionId": colID,
			"documentId":          docID,
			"teamId":              r.Actor.TeamID(),
			"revokedAt":           "",
		})
		if err != nil {
			return err
		}
		if rec == nil {
			rec, err = h.createShare(r, tx, target, published, includeChildren, settings)
		} else if published && !rec.GetBool("published") {
			// Defaults only apply to new rows, so publish an existing
			// share explicitly.
			err = h.publish(r, tx, rec, settings)
		}
		if err != nil {
			return err
		}
		if s, err = loadOne(tx, r.Actor, rec); err != nil {
			return err
		}
		if s.GetBool("published") {
			if !r.Actor.CanTeam("share", h.deps.Auth.CloudHosted) ||
				(target.Document != nil && !policy.CanDocument(r.Actor, "share", target.Document)) ||
				(target.Collection != nil && !policy.CanCollection(r.Actor, "share", target.Collection)) {
				return api.AuthorizationError()
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return h.respond(r, s, present.ShareOptions{})
}

// loadDocument is Document.findByPk with the actor's memberships: a 404
// when there is no such document.
func (h *handlers) loadDocument(r *service.Request, app core.App, id string) (*policy.Document, error) {
	rec, err := findDocument(app, id)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, api.NotFoundError()
	}
	return policy.LoadDocument(app, r.Actor, rec)
}

// createShare stores a new share for the target with the request's
// settings.
func (h *handlers) createShare(r *service.Request, tx core.App, target *policy.Share, published, includeChildren bool, settings map[string]any) (*core.Record, error) {
	col, err := tx.FindCollectionByNameOrId(sharesName)
	if err != nil {
		return nil, err
	}
	rec := records.New(col)
	rec.Set("teamId", r.Actor.TeamID())
	rec.Set("userId", r.Actor.ID())
	colID, docID := targetIDs(target)
	rec.Set("outlineCollectionId", colID)
	rec.Set("documentId", docID)
	rec.Set("published", published)
	rec.Set("includeChildDocuments", published || includeChildren)
	// The model's default, which the column's differs from.
	rec.Set("allowIndexing", false)
	if _, ok := settings["expiresAt"]; !ok {
		if at, ok := defaultExpiry(r.Actor); ok {
			rec.Set("expiresAt", at)
		}
	}
	for k, v := range settings {
		rec.Set(k, v)
	}
	return rec, h.save(r, tx, rec, reqctx.EventOptions{})
}

// publish publishes an existing share, which needs the share abilities on
// the team and the share.
func (h *handlers) publish(r *service.Request, tx core.App, rec *core.Record, settings map[string]any) error {
	s, err := loadOne(tx, r.Actor, rec)
	if err != nil {
		return err
	}
	if !r.Actor.CanTeam("share", h.deps.Auth.CloudHosted) {
		return api.AuthorizationError()
	}
	if err := authorize(r, "update", s); err != nil {
		return err
	}
	rec.Set("published", true)
	rec.Set("includeChildDocuments", true)
	if at, ok := settings["expiresAt"]; ok {
		rec.Set("expiresAt", at)
	}
	return h.save(r, tx, rec, reqctx.EventOptions{})
}

// defaultExpiry is Team.defaultShareExpiresAt: the workspace's default
// expiry from now, for teams entitled to advanced security.
func defaultExpiry(a *policy.Actor) (time.Time, bool) {
	days, _ := a.Preference("defaultShareExpiryDays").(float64)
	if days == 0 || !a.Entitled(policy.FeatureAdvancedSecurity) {
		return time.Time{}, false
	}
	return time.Now().AddDate(0, 0, int(days)), true
}

// save stores the share with an audit event, after the checks of the Share
// model: a urlId unique among the team's live shares.
func (h *handlers) save(r *service.Request, tx core.App, rec *core.Record, opts reqctx.EventOptions) error {
	if urlID := rec.GetString("urlId"); urlID != "" && rec.GetString("revokedAt") == "" {
		taken, err := findShare(tx,
			dbx.HashExp{"urlId": urlID, "teamId": rec.GetString("teamId"), "revokedAt": ""},
			dbx.Not(dbx.HashExp{"id": rec.Id}),
		)
		if err != nil {
			return err
		}
		if taken != nil {
			return api.ValidationError("urlId must be unique (urlId)")
		}
	}
	return tx.SaveWithContext(r.Audited(opts), rec)
}

// targetIDs are the ids of the collection and document a share is for,
// "" for none.
func targetIDs(s *policy.Share) (collectionID, documentID string) {
	if s.Collection != nil {
		collectionID = s.Collection.Id
	}
	if s.Document != nil {
		documentID = s.Document.Id
	}
	return collectionID, documentID
}

// --- shares.update ---------------------------------------------------------

func (h *handlers) update(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	set, err := readSettings(b, true)
	if err != nil {
		return err
	}
	for _, key := range []string{"published", "includeChildDocuments"} {
		v, ok, err := api.Get[bool](b, key)
		if err != nil {
			return err
		}
		if ok {
			set[key] = v
		}
	}
	// Publishing includes child documents unless the request says otherwise.
	if published, _ := set["published"].(bool); published {
		if _, ok := set["includeChildDocuments"]; !ok {
			set["includeChildDocuments"] = true
		}
	}
	if b.Has("title") {
		title, err := b.String("title")
		if err != nil {
			return err
		}
		if utf8.RuneCountInString(title) > maxTitleLength {
			return api.ValidationError("title: Too big: expected string to have <=%d characters", maxTitleLength)
		}
		set["title"] = title
	}
	if b.Has("iconUrl") {
		iconURL, err := b.String("iconUrl")
		if err != nil {
			return err
		}
		if utf8.RuneCountInString(iconURL) > maxIconURLLength {
			return api.ValidationError("iconUrl: Too big: expected string to have <=%d characters", maxIconURLLength)
		}
		if !b.IsNull("iconUrl") && (iconURL == "" || !oauth.IsURLOrRelativePath(iconURL)) {
			return api.ValidationError("iconUrl: Must be a valid url")
		}
		set["iconUrl"] = iconURL
	}
	if !r.Actor.CanTeam("share", h.deps.Auth.CloudHosted) {
		return api.AuthorizationError()
	}

	var s *share
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if s, err = findByID(tx, r.Actor, id); err != nil {
			return err
		}
		if err := authorize(r, "update", s); err != nil {
			return err
		}
		for k, v := range set {
			s.Set(k, v)
		}
		return h.save(r, tx, s.Record, reqctx.EventOptions{})
	})
	if err != nil {
		return err
	}
	return h.respond(r, s, present.ShareOptions{IsAdmin: r.Actor.IsAdmin()})
}

// --- shares.revoke ---------------------------------------------------------

func (h *handlers) revoke(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		s, err := findByID(tx, r.Actor, id)
		if err != nil {
			return err
		}
		if s == nil || (s.Collection == nil && s.Document == nil) {
			return api.NotFoundError()
		}
		if err := authorize(r, "revoke", s); err != nil {
			return err
		}
		s.Set("revokedAt", time.Now())
		s.Set("revokedById", r.Actor.ID())
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "revoke"}), s.Record)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}
