package documents

import (
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/filter"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/shares"
)

// This file is the shareId form of documents.info and documents.search,
// which serve a public share's pages to people who may not be signed in.

// loadShare is loadPublicShare for a request's shareId: the share in the
// request's workspace, with the document of documentID ("" for the share's
// own).
func (h *handlers) loadShare(r *service.Request, shareID, documentID string) (*shares.Public, error) {
	team, err := shares.RequestTeam(r.E, h.deps.Auth)
	if err != nil {
		return nil, err
	}
	var teamID string
	if team != nil {
		teamID = team.Id
	}
	return shares.LoadPublic(r.E.App, shareID, teamID, documentID)
}

// publicOptions are how a share's documents are presented to who cannot
// read them: under the share's path, with attachments signed.
func (h *handlers) publicOptions(p *shares.Public, shareID string) present.PublicOptions {
	return present.PublicOptions{
		ShareID:          shareID,
		IncludeUpdatedAt: p.Share.GetBool("showLastUpdated"),
		SignURL: func(key string) (string, error) {
			return h.deps.Files.SignedURL(key, present.SignedURLExpiry)
		},
	}
}

// shareInfo is documents.info with a shareId: the shared document, or the
// one of id in the shared tree. A viewer who cannot read it as a member
// gets its public form and no policies.
func (h *handlers) shareInfo(r *service.Request, b api.Body) error {
	shareID, err := shares.ReadID(b, "shareId", false)
	if err != nil {
		return err
	}
	var id string
	if b.Set("id") {
		if id, err = b.ID("id"); err != nil {
			return err
		}
	}
	apiVersion, err := infoAPIVersion(r, b)
	if err != nil {
		return err
	}
	p, err := h.loadShare(r, shareID, id)
	if err != nil {
		return err
	}
	if p.Document == nil {
		return api.NotFoundError("Document could not be found for shareId")
	}

	// Backlinks are only those within the shared tree.
	var backlinkIDs []string
	if ids := p.TreeIDs(); ids != nil {
		backlinkIDs = []string{}
		err := r.E.App.DB().Select("reverseDocumentId").From("relationships").
			Where(dbx.HashExp{"documentId": p.Document.Id, "type": "backlink"}).
			AndWhere(dbx.In("reverseDocumentId", list.ToInterfaceSlice(ids)...)).
			Column(&backlinkIDs)
		if err != nil {
			return err
		}
	}

	docs, err := policy.LoadDocuments(r.E.App, r.Actor, []*core.Record{p.Document}, false)
	if err != nil {
		return err
	}
	isPublic := !policy.CanDocument(r.Actor, "read", docs[0])
	var data map[string]any
	if isPublic {
		opts := h.publicOptions(p, shareID)
		opts.BacklinkIDs = backlinkIDs
		data, err = r.Present.PublicDocument(r.Ctx, p.Document, opts)
	} else {
		data, err = r.Present.Document(r.Ctx, docs[0], present.DocumentOptions{BacklinkIDs: backlinkIDs})
	}
	if err != nil {
		return err
	}
	var body any = data
	if apiVersion >= 2 {
		body = map[string]any{"document": data}
	}
	res := map[string]any{"data": body}
	if !isPublic {
		res["policies"] = policy.DocumentPolicies(r.Actor, docs)
	}
	return api.OK(r.E, res)
}

// cannotReadShare is whether the viewer of a share's search cannot read
// the shared collection, or else the shared document, as a member, so its
// results are presented in their public form.
func cannotReadShare(r *service.Request, p *shares.Public) (bool, error) {
	if p.Share.GetString("outlineCollectionId") != "" && p.Collection != nil {
		c, err := policy.LoadCollection(r.E.App, r.Actor, p.Collection)
		if err != nil {
			return false, err
		}
		return !policy.CanCollection(r.Actor, "read", c), nil
	}
	if p.Document == nil {
		return true, nil
	}
	docs, err := policy.LoadDocuments(r.E.App, r.Actor, []*core.Record{p.Document}, false)
	if err != nil {
		return false, err
	}
	return !policy.CanDocument(r.Actor, "read", docs[0]), nil
}

// scopeToShare narrows a share's search to the shared collection, or the
// shared document's, and expands the documentId filters to their
// descendants in the share's team (expandDocumentIdLeaves with teamId).
// Loading the share authorized the search, so there is no access check.
func (s *searchRequest) scopeToShare(r *service.Request, subtrees map[string][]string) error {
	scopeID := s.share.Share.GetString("outlineCollectionId")
	if scopeID == "" && s.share.Document != nil {
		scopeID = s.share.Document.GetString("outlineCollectionId")
	}
	if scopeID != "" {
		s.filters = append(s.filters, filter.Condition("collectionId", "eq", scopeID))
	}
	teamID := s.share.Share.GetString("teamId")
	for _, id := range list.ToUniqueStringSlice(filter.Values(filter.Combine(s.filters), "documentId")) {
		subtrees[id] = []string{id}
		var found []string
		err := r.E.App.DB().Select("id").From(documentsName).
			Where(dbx.HashExp{"id": id, "teamId": teamID}).Column(&found)
		if err != nil {
			return err
		}
		if len(found) == 0 {
			continue
		}
		children, err := childDocumentIDs(r.E.App, id, "")
		if err != nil {
			return err
		}
		subtrees[id] = append(subtrees[id], children...)
	}
	return nil
}

// shareScope is searchForTeam's scope for a share: the published,
// unarchived documents of the shared tree, in the share's team.
func (s *searchRequest) shareScope() query {
	ids := s.share.TreeIDs()
	if ids == nil {
		ids = []string{s.share.Share.GetString("documentId")}
	}
	return query{
		includeDrafts: true,
		teamID:        s.share.Share.GetString("teamId"),
		where: []dbx.Expression{
			listable,
			isPublished,
			dbx.HashExp{"documents.archivedAt": ""},
			dbx.In("documents.id", list.ToInterfaceSlice(ids)...),
		},
	}
}
