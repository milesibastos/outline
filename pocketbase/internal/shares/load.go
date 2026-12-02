// Package shares holds what other endpoint groups need of Outline's public
// shares (server/commands/shareLoader.ts). The shares.* endpoints are
// roadmap task F3.3.
package shares

import (
	"cmp"
	"database/sql"
	"errors"
	"regexp"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// ValidID reports whether id is a uuid or a share slug (zodShareIdType).
func ValidID(id string) bool {
	_, ok := urls.CanonicalUUID(id)
	return ok || slug.MatchString(id)
}

// Public is a published share with the records it is loaded with.
type Public struct {
	Share *core.Record
	Team  *core.Record

	// Document is the shared document, or the one of its tree that was asked
	// for; nil for a shared collection.
	Document *core.Record

	// Collection is the shared collection, or the shared document's.
	Collection *core.Record
}

// LoadPublic is loadPublicShare without a collectionId: the published,
// unrevoked share by id, or by urlId within teamID. A share that is missing,
// expired, of another team, of a suspended team or of archived content is
// not found; one whose team or collection disallows sharing is an
// authorization error. With documentID (a uuid or urlId slug), Document is
// that document, which must be the shared one or, when the share includes
// child documents, in the shared tree. A document imported during a trial
// needs payment.
func LoadPublic(app core.App, id, teamID, documentID string) (*Public, error) {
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
	p.Team = team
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

	if documentID != "" && !isDocument(p.Document, documentID) {
		doc, err := records.FindByPk(app, "documents", documentID, false)
		if err != nil {
			return nil, err
		}
		if doc == nil {
			return nil, api.NotFoundError()
		}
		if !inSharedTree(p, doc.Id) {
			return nil, api.AuthorizationError()
		}
		p.Document = doc
	}
	if trialImport(p.Document) {
		return nil, api.PaymentRequiredError()
	}
	return p, nil
}

// CanonicalURL is Share.canonicalUrl: the share's custom domain, or its
// path on the team's URL.
func CanonicalURL(cfg auth.Config, share, team *core.Record) string {
	if domain := share.GetString("domain"); domain != "" {
		return auth.HostURL(cfg, domain)
	}
	id := cmp.Or(share.GetString("urlId"), share.Id)
	return auth.TeamURL(cfg, team) + "/s/" + id
}

// isDocument reports whether id (a uuid or urlId slug) names doc.
func isDocument(doc *core.Record, id string) bool {
	if doc == nil {
		return false
	}
	uuid, urlID := urls.ParseID(id)
	return uuid == doc.Id || urlID != "" && urlID == doc.GetString("urlId")
}

// inSharedTree reports whether a document is shared by p: the shared
// document itself or, when the share includes child documents, a document
// of the shared tree (the collection's structure, or the shared document's
// node of it).
func inSharedTree(p *Public, id string) bool {
	if !p.Share.GetBool("includeChildDocuments") {
		return p.Share.GetString("documentId") == id
	}
	if p.Collection == nil {
		return false
	}
	var tree []node
	_ = p.Collection.UnmarshalJSONField("documentStructure", &tree)
	if p.Share.GetString("outlineCollectionId") == "" {
		root := findNode(tree, p.Share.GetString("documentId"))
		if root == nil {
			return false
		}
		tree = []node{*root}
	}
	return findNode(tree, id) != nil
}

// node is the part of a NavigationNode the shared tree is searched by.
type node struct {
	ID       string `json:"id"`
	Children []node `json:"children"`
}

func findNode(nodes []node, id string) *node {
	for i := range nodes {
		if nodes[i].ID == id {
			return &nodes[i]
		}
		if found := findNode(nodes[i].Children, id); found != nil {
			return found
		}
	}
	return nil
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
