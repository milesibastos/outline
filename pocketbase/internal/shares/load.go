package shares

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/present"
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
//
// @return the ids of the shared tree, or nil when there is none.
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

// LoadForRequest is LoadPublic for a request: a urlId is looked up in the
// request's workspace, which on a share's custom domain is the share's.
//
// @param e the request.
// @param cfg the deployment settings the request's workspace is found with.
// @param id the share's id or urlId slug.
// @param documentID the document of the shared tree asked for, "" for the shared one.
// @return the share with its records.
// @throws the API errors of shares.info.
func LoadForRequest(e *core.RequestEvent, cfg auth.Config, id, documentID string) (*Public, error) {
	team, err := requestTeam(e, cfg)
	if err != nil {
		return nil, err
	}
	return LoadPublic(e.App, id, teamID(team), documentID)
}

// PresentOptions are how the share's content is presented to a viewer who
// cannot read it as a member: under shareID's path (the id or slug the
// viewer used), with attachments signed by fc.
//
// @param shareID the share id or slug internal links move under.
// @param fc the file settings attachments are signed with.
// @return the options of the public presenters.
func (p *Public) PresentOptions(shareID string, fc files.Config) present.PublicOptions {
	return presentOptions(p.Share, shareID, fc)
}

// CanonicalURL is Share.canonicalUrl: the share's custom domain, or its
// path on the team's URL.
func CanonicalURL(cfg auth.Config, share, team *core.Record) string {
	return auth.ShareURL(cfg, team, share)
}

func presentOptions(share *core.Record, shareID string, fc files.Config) present.PublicOptions {
	return present.PublicOptions{
		ShareID:          shareID,
		IncludeUpdatedAt: share.GetBool("showLastUpdated"),
		SignURL: func(key string) (string, error) {
			return fc.SignedURL(key, present.SignedURLExpiry)
		},
	}
}
