// Package shares holds what other endpoint groups need of Outline's public
// shares (server/commands/shareLoader.ts). The shares.* endpoints are
// roadmap task F3.3.
package shares

import (
	"database/sql"
	"errors"
	"regexp"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// ValidID reports whether id is a uuid or a share slug (zodShareIdType).
func ValidID(id string) bool {
	_, ok := urls.CanonicalUUID(id)
	return ok || slug.MatchString(id)
}

// Public is a published share with the records it is loaded with.
type Public struct {
	Share *core.Record

	// Document is the shared document, nil for a shared collection.
	Document *core.Record

	// Collection is the shared collection, or the shared document's.
	Collection *core.Record
}

// LoadPublic is loadPublicShare without a documentId or collectionId: the
// published, unrevoked share by id, or by urlId within teamID. A share that
// is missing, expired, of another team, of a suspended team or of archived
// content is not found; one whose team or collection disallows sharing is
// an authorization error, and one of a document imported during a trial
// needs payment.
func LoadPublic(app core.App, id, teamID string) (*Public, error) {
	// A share of another team is not found either.
	where := dbx.HashExp{"revokedAt": "", "published": true}
	if teamID != "" {
		where["teamId"] = teamID
	}
	if uuid, ok := urls.CanonicalUUID(id); ok {
		where["id"] = uuid
	} else if slug.MatchString(id) {
		if teamID == "" {
			return nil, api.InvalidRequestError("teamId required for fetching share using urlId")
		}
		where["urlId"] = id
	} else {
		return nil, api.NotFoundError()
	}
	share := &core.Record{}
	err := app.RecordQuery("shares").AndWhere(where).Limit(1).One(share)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, api.NotFoundError()
	}
	if err != nil {
		return nil, err
	}
	if expires := share.GetDateTime("expiresAt"); !expires.IsZero() && !expires.Time().After(time.Now()) {
		return nil, api.NotFoundError()
	}

	p := &Public{Share: share}
	team, err := find(app, "teams", share.GetString("teamId"))
	if err != nil {
		return nil, err
	}
	if p.Document, err = find(app, "documents", share.GetString("documentId")); err != nil {
		return nil, err
	}
	collectionID := share.GetString("outlineCollectionId")
	if collectionID == "" && p.Document != nil {
		collectionID = p.Document.GetString("outlineCollectionId")
	}
	if p.Collection, err = find(app, "collections", collectionID); err != nil {
		return nil, err
	}

	if team == nil || !team.GetDateTime("suspendedAt").IsZero() || archived(p.Document) || (share.GetString("outlineCollectionId") != "" && archived(p.Collection)) {
		return nil, api.NotFoundError()
	}

	draftWithoutCollection := p.Document != nil && p.Document.GetDateTime("publishedAt").IsZero() &&
		p.Document.GetString("outlineCollectionId") == ""
	if !team.GetBool("sharing") || (!draftWithoutCollection && (p.Collection == nil || !p.Collection.GetBool("sharing"))) {
		return nil, api.AuthorizationError()
	}
	if trialImport(p.Document) {
		return nil, api.PaymentRequiredError()
	}
	return p, nil
}

// slug is UrlHelper.SHARE_URL_SLUG_REGEX, a share's custom urlId.
var slug = regexp.MustCompile(`^[0-9a-z-]+$`)

func archived(r *core.Record) bool { return r != nil && !r.GetDateTime("archivedAt").IsZero() }

// trialImport is Document.isTrialImport: a document imported during a trial,
// which loadPublicShare refuses with a payment required error.
func trialImport(d *core.Record) bool {
	if d == nil || d.GetString("importId") == "" {
		return false
	}
	var meta map[string]any
	_ = d.UnmarshalJSONField("sourceMetadata", &meta)
	switch v := meta["trial"].(type) {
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

// find returns the record with id, or nil when id is empty or the record
// is missing or deleted (the paranoid includes of Share.findOne).
func find(app core.App, collection, id string) (*core.Record, error) {
	if id == "" {
		return nil, nil
	}
	rec, err := app.FindRecordById(collection, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !rec.GetDateTime("deletedAt").IsZero() {
		return nil, nil
	}
	return rec, err
}
