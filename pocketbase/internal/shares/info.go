package shares

import (
	"net/http"
	"slices"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// ReadID reads a zodShareIdType key: a uuid, in the lowercase form ids
// are stored in, or a share slug. It is "" when the key is not set and
// optional.
//
// @param b the request body.
// @param key the key the share id is sent in.
// @param optional whether the key may be left out.
// @return the share id, or "" when an optional key is not set.
// @throws a validation error when the value is neither a uuid nor a slug.
func ReadID(b api.Body, key string, optional bool) (string, error) {
	if optional && !b.Set(key) {
		return "", nil
	}
	id, _, _ := api.Get[string](b, key)
	if canonical, ok := urls.CanonicalUUID(id); ok {
		return canonical, nil
	}
	if !slugRe.MatchString(id) {
		return "", api.ValidationError("%s: Must be a valid UUID or share slug", key)
	}
	return id, nil
}

// --- shares.info -----------------------------------------------------------

// info answers a public link's share with what its page shows when id is
// sent, and otherwise the share of a collection or document, with the
// share it inherits from a parent, for the share popover.
func (h *handlers) info(r *service.Request, b api.Body) error {
	id, err := ReadID(b, "id", true)
	if err != nil {
		return err
	}
	var ids [2]string
	for i, key := range []string{"collectionId", "documentId"} {
		if b.Set(key) {
			if ids[i], err = b.ID(key); err != nil {
				return err
			}
		}
	}
	collectionID, documentID := ids[0], ids[1]
	if id == "" && collectionID == "" && documentID == "" {
		return api.ValidationError("body: one of id, collectionId, or documentId is required")
	}

	// Shares store canonical ids, so a slug or an uppercase uuid is resolved
	// before it is compared with them.
	if collectionID, err = canonicalID(r.E.App, "collections", collectionID); err != nil {
		return err
	}
	if documentID, err = canonicalID(r.E.App, "documents", documentID); err != nil {
		return err
	}
	if id != "" {
		return h.publicInfo(r, id, collectionID, documentID)
	}
	if r.Actor == nil {
		return api.AuthenticationError("Authentication required")
	}
	shares, err := h.withParent(r, collectionID, documentID)
	if err != nil {
		return err
	}
	if len(shares) == 0 {
		return r.E.NoContent(http.StatusNoContent)
	}
	data, policies := h.presentAll(r, shares, present.ShareOptions{IsAdmin: r.Actor.IsAdmin()})
	return api.OK(r.E, map[string]any{
		"data":     map[string]any{"shares": data},
		"policies": policies,
	})
}

// canonicalID is the stored id of the collection or document that id, a
// uuid in any letter case or a slug, names, deleted ones included. An id
// that names nothing is returned as it was sent.
func canonicalID(app core.App, table, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	rec, err := records.FindByPk(app, table, id, true)
	if err != nil || rec == nil {
		return id, err
	}
	return rec.Id, nil
}

// publicInfo answers shares.info for a public link.
func (h *handlers) publicInfo(r *service.Request, id, collectionID, documentID string) error {
	team, err := requestTeam(r.E, h.deps.Auth)
	if err != nil {
		return err
	}
	ps, err := loadPublic(r.E.App, id, collectionID, documentID, teamID(team))
	if err != nil {
		return err
	}
	s, err := loadOne(r.E.App, r.Actor, ps.share)
	if err != nil {
		return err
	}

	// A signed in viewer who can read them sees them as a member. The
	// share's own collection and document come with its memberships.
	collection := s.Collection
	document := s.Document
	if ps.document != nil && (document == nil || document.Id != ps.document.Id) {
		if document, err = policy.LoadDocument(r.E.App, r.Actor, ps.document); err != nil {
			return err
		}
	}
	pub := presentOptions(ps.share, ps.share.Id, h.cfg.Files)
	var collectionData, documentData any
	if ps.collection != nil {
		if policy.CanCollection(r.Actor, "read", collection) {
			collectionData, err = r.Present.Collection(r.Ctx, ps.collection, present.CollectionOptions{})
		} else {
			collectionData, err = r.Present.PublicCollection(r.Ctx, ps.collection, pub)
		}
		if err != nil {
			return err
		}
	}
	if ps.document != nil {
		if policy.CanDocument(r.Actor, "read", document) {
			documentData, err = r.Present.Document(r.Ctx, document, present.DocumentOptions{})
		} else {
			documentData, err = r.Present.PublicDocument(r.Ctx, ps.document, pub)
		}
		if err != nil {
			return err
		}
	}

	opts := present.ShareOptions{
		IsAdmin:  r.Actor.IsAdmin() && r.Actor.TeamID() == s.GetString("teamId"),
		IsPublic: !policy.CanShare(r.Actor, "read", s.Share),
	}
	data, policies := h.presentAll(r, []*share{s}, opts)
	brandingPublic, _ := policy.TeamPreference(ps.team, "publicBranding").(bool)
	return api.OK(r.E, map[string]any{
		"data": map[string]any{
			"shares":     data,
			"sharedTree": ps.tree,
			"team":       present.PublicTeam(ps.team, brandingPublic),
			"collection": collectionData,
			"document":   documentData,
		},
		"policies": policies,
	})
}

// publicShare is what a public link shows (loadPublicShare).
type publicShare struct {
	share, team *core.Record

	// collection is the shared collection, nil for a document share.
	collection *core.Record

	// document is the shared document, or the document of the tree that
	// was asked for.
	document *core.Record

	// tree is the shared collection or document with the documents under
	// it, nil when child documents are not shared.
	tree *node
}

// loadPublic is loadPublicShare: the published, live share with the id or
// urlId (which needs teamID), and the collection or document of it that was
// asked for. A share that does not exist, has expired, belongs to another
// workspace or a suspended one, or shares something archived is not found;
// a share whose workspace or collection no longer allows sharing is
// refused. teamID is the request's workspace, "" for none.
func loadPublic(app core.App, id, collectionID, documentID, teamID string) (*publicShare, error) {
	where := dbx.HashExp{"revokedAt": "", "published": true}
	if canonical, isUUID := urls.CanonicalUUID(id); isUUID {
		where["id"] = canonical
	} else if slugRe.MatchString(id) {
		if teamID == "" {
			return nil, api.InvalidRequestError("teamId required for fetching share using urlId")
		}
		where["urlId"], where["teamId"] = id, teamID
	} else {
		where["id"] = id
	}
	rec, err := findShare(app, where)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, api.NotFoundError()
	}
	ps := &publicShare{share: rec}
	if ps.team, err = liveRecord(app, "teams", rec.GetString("teamId")); err != nil {
		return nil, err
	}
	if ps.collection, err = liveRecord(app, "collections", rec.GetString("outlineCollectionId")); err != nil {
		return nil, err
	}
	shared, err := findDocument(app, rec.GetString("documentId"))
	if err != nil {
		return nil, err
	}
	var parent *core.Record
	if shared != nil {
		if parent, err = liveRecord(app, "collections", shared.GetString("outlineCollectionId")); err != nil {
			return nil, err
		}
	}

	if ps.team == nil || isExpired(rec) ||
		(teamID != "" && rec.GetString("teamId") != teamID) ||
		!ps.team.GetDateTime("suspendedAt").IsZero() ||
		(ps.collection != nil && !ps.collection.GetDateTime("archivedAt").IsZero()) ||
		(shared != nil && !shared.GetDateTime("archivedAt").IsZero()) {
		return nil, api.NotFoundError()
	}

	draftWithoutCollection := shared != nil && shared.GetDateTime("publishedAt").IsZero() && shared.GetString("outlineCollectionId") == ""
	associated := ps.collection
	if associated == nil {
		associated = parent
	}
	if !ps.team.GetBool("sharing") || (!draftWithoutCollection && (associated == nil || !associated.GetBool("sharing"))) {
		return nil, api.AuthorizationError()
	}

	switch {
	case ps.collection != nil:
		ps.tree = collectionTree(ps.collection)
	case shared != nil && rec.GetBool("includeChildDocuments") && associated != nil:
		ps.tree = documentTree(associated, shared.Id)
	}
	if ps.tree != nil && rec.GetString("domain") != "" {
		ps.tree.URL = ""
	}

	if collectionID != "" && collectionID != rec.GetString("outlineCollectionId") {
		return nil, api.AuthorizationError()
	}
	ps.document = shared
	if documentID != "" && documentID != rec.GetString("documentId") {
		// Document.findByPk includes drafts. They are not in the shared
		// tree, so a draft other than the shared document is refused below.
		doc, err := findDocument(app, documentID)
		if err != nil {
			return nil, err
		}
		if doc == nil {
			return nil, api.NotFoundError()
		}

		// The shared document named by its slug is the shared document, as
		// by its id, even when it is not in the tree (a draft). Unlike Node,
		// the tree check does not override this when child documents are
		// included.
		accessible := rec.GetString("documentId") == doc.Id
		if !accessible && rec.GetBool("includeChildDocuments") {
			accessible = list.ExistInSlice(doc.Id, ps.tree.ids())
		}
		if !accessible {
			return nil, api.AuthorizationError()
		}
		ps.document = doc
	}
	if ps.document != nil && isTrialImport(ps.document) {
		return nil, api.PaymentRequiredError()
	}
	return ps, nil
}

// teamID is the team's id, "" for none.
func teamID(team *core.Record) string {
	if team == nil {
		return ""
	}
	return team.Id
}

// liveRecord finds a record that is not deleted, or nil.
func liveRecord(app core.App, collection, id string) (*core.Record, error) {
	if id == "" {
		return nil, nil
	}
	return auth.LiveRecord(app, collection, id)
}

// isTrialImport is Document.isTrialImport: imported during a trial, so not
// shown until the workspace upgrades. sourceMetadata.trial is tested for
// JavaScript truthiness, as by internal/documents.
func isTrialImport(d *core.Record) bool {
	if d.GetString("importId") == "" {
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

// withParent is loadShareWithParent: the live share of the collection or
// document, and for a document the published share it inherits, from its
// collection or else from the nearest parent document shared with its
// children. It is empty when there is neither.
func (h *handlers) withParent(r *service.Request, collectionID, documentID string) ([]*share, error) {
	app, a := r.E.App, r.Actor
	where := dbx.HashExp{"revokedAt": "", "teamId": a.TeamID()}
	if collectionID != "" {
		where["outlineCollectionId"] = collectionID
	} else {
		where["documentId"] = documentID
	}
	rec, err := findShare(app, where)
	if err != nil {
		return nil, err
	}
	var own *share
	if rec != nil {
		if own, err = loadOne(app, a, rec); err != nil {
			return nil, err
		}
	}

	if collectionID != "" {
		if own == nil {
			return nil, nil
		}
		if err := authorize(r, "read", own); err != nil {
			return nil, err
		}
		if !policy.CanCollection(a, "read", own.Collection) {
			return nil, api.AuthorizationError()
		}
		return []*share{own}, nil
	}

	var document *policy.Document
	if own != nil {
		if err := authorize(r, "read", own); err != nil {
			return nil, err
		}
		if !policy.CanDocument(a, "read", own.Document) {
			return nil, api.AuthorizationError()
		}
		document = own.Document
	} else {
		rec, err := findDocument(app, documentID)
		if err != nil {
			return nil, err
		}
		if rec != nil {
			if document, err = policy.LoadDocument(app, a, rec); err != nil {
				return nil, err
			}
		}
	}
	if document == nil || !policy.CanDocument(a, "read", document) {
		return nil, nil
	}

	out := []*share{}
	if own != nil {
		out = append(out, own)
	}
	parent, err := h.parentShare(r, document)
	if err != nil {
		return nil, err
	}
	if parent != nil {
		out = append(out, parent)
	}
	return out, nil
}

// parentShare is the published, unexpired share a document inherits: its
// collection's, when the actor can read it, else the share that includes
// children of its nearest parent document, the oldest first. Drafts and
// archived documents are not in the shared tree, so they inherit none from
// a parent document.
func (h *handlers) parentShare(r *service.Request, d *policy.Document) (*share, error) {
	app, a := r.E.App, r.Actor
	collectionID := d.GetString("outlineCollectionId")
	if collectionID == "" {
		return nil, nil
	}
	live := dbx.And(dbx.HashExp{"revokedAt": "", "published": true, "teamId": a.TeamID()}, notExpired())
	rec, err := findShare(app, live, dbx.HashExp{"outlineCollectionId": collectionID})
	if err != nil {
		return nil, err
	}
	if rec != nil {
		s, err := loadOne(app, a, rec)
		if err != nil {
			return nil, err
		}
		if policy.CanShare(a, "read", s.Share) && policy.CanCollection(a, "read", s.Collection) {
			return s, nil
		}
	}

	if d.IsDraft() || !d.GetDateTime("archivedAt").IsZero() {
		return nil, nil
	}
	parents, err := parentDocumentIDs(app, d.Record)
	if err != nil || len(parents) == 0 {
		return nil, err
	}
	var recs []*core.Record
	err = app.RecordQuery(sharesName).
		AndWhere(live).
		AndWhere(dbx.HashExp{"includeChildDocuments": true, "documentId": list.ToInterfaceSlice(parents)}).
		OrderBy("createdAt ASC").
		All(&recs)
	if err != nil {
		return nil, err
	}

	// parents is nearest first; the stable sort keeps the oldest share of
	// each parent first.
	depth := make(map[string]int, len(parents))
	for i, id := range parents {
		depth[id] = i
	}
	slices.SortStableFunc(recs, func(x, y *core.Record) int {
		return depth[x.GetString("documentId")] - depth[y.GetString("documentId")]
	})
	shares, err := load(app, a, recs...)
	if err != nil {
		return nil, err
	}
	for _, s := range shares {
		if policy.CanShare(a, "read", s.Share) && policy.CanDocument(a, "read", s.Document) {
			return s, nil
		}
	}
	return nil, nil
}

// parentDocumentIDs is Document.findAllParentDocumentIds: the document's
// live ancestors, nearest first.
func parentDocumentIDs(app core.App, d *core.Record) ([]string, error) {
	parent := d.GetString("parentDocumentId")
	if parent == "" {
		return nil, nil
	}
	var ids []string
	err := app.DB().NewQuery(`
		WITH RECURSIVE parents(id, parentDocumentId, depth) AS (
			SELECT id, parentDocumentId, 1 FROM documents WHERE id = {:parent} AND deletedAt = ''
			UNION ALL
			SELECT d.id, d.parentDocumentId, p.depth + 1 FROM documents d
			JOIN parents p ON d.id = p.parentDocumentId
			WHERE d.deletedAt = ''
		)
		SELECT id FROM parents ORDER BY depth`).
		Bind(dbx.Params{"parent": parent}).
		Column(&ids)
	return ids, err
}
