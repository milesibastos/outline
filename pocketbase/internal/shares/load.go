package shares

import (
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// ValidID reports whether id is a uuid or a share slug (zodShareIdType).
func ValidID(id string) bool {
	_, ok := urls.CanonicalUUID(id)
	return ok || slugRe.MatchString(id)
}

// Public is a published share with the records it is loaded with, for the
// endpoint groups that serve public content (emojis.redirect, urls.unfurl).
type Public struct {
	Share *core.Record
	Team  *core.Record

	// Document is the shared document, or the one of its tree that was asked
	// for; nil for a shared collection.
	Document *core.Record

	// Collection is the shared collection, or the shared document's.
	Collection *core.Record

	tree *node
}

// TreeIDs are the ids in the shared tree (getAllIdsInSharedTree): the
// shared collection or document and the published documents under it. It
// is nil when the share does not include child documents.
func (p *Public) TreeIDs() []string { return p.tree.ids() }

// LoadPublic is loadPublicShare without a collectionId: the published,
// unrevoked share by id, or by urlId within teamID ("" for none, which a
// urlId needs). With documentID (a uuid or urlId slug), Document is that
// document, which must be the shared one or, when the share includes child
// documents, in the shared tree. It returns the API errors of shares.info.
func LoadPublic(app core.App, id, teamID, documentID string) (*Public, error) {
	ps, err := loadPublic(app, id, "", documentID, teamID)
	if err != nil {
		return nil, err
	}
	p := &Public{Share: ps.share, Team: ps.team, Document: ps.document, Collection: ps.collection, tree: ps.tree}
	if p.Collection == nil && ps.document != nil {
		if p.Collection, err = liveRecord(app, "collections", ps.document.GetString("outlineCollectionId")); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// CanonicalURL is Share.canonicalUrl: the share's custom domain, or its
// path on the team's URL.
func CanonicalURL(cfg auth.Config, share, team *core.Record) string {
	return auth.ShareURL(cfg, team, share)
}
