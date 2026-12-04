package documents

import (
	"encoding/json"
	"slices"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/filter"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/shares"
)

// This file is the shareId form of documents.info and documents.search,
// which serve a public share's pages to people who may not be signed in.

// readsAsMember is whether the viewer of a share can read doc as a member,
// with doc loaded for its policies. Anonymous viewers never can.
func readsAsMember(r *service.Request, doc *core.Record) (*policy.Document, bool, error) {
	if r.Actor == nil {
		return nil, false, nil
	}
	d, err := policy.LoadDocument(r.E.App, r.Actor, doc)
	if err != nil {
		return nil, false, err
	}
	return d, policy.CanDocument(r.Actor, "read", d), nil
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
	p, err := shares.LoadForRequest(r.E, h.deps.Auth, shareID, id)
	if err != nil {
		return err
	}
	if p.Document == nil {
		return api.NotFoundError("Document could not be found for shareId")
	}

	// Backlinks are only those within the shared tree.
	var backlinkIDs []string
	if ids := p.TreeIDs(); ids != nil {
		var all []string
		err := r.E.App.DB().Select("reverseDocumentId").From("relationships").
			Where(dbx.HashExp{"documentId": p.Document.Id, "type": "backlink"}).
			Column(&all)
		if err != nil {
			return err
		}
		backlinkIDs = slices.DeleteFunc(all, func(id string) bool { return !slices.Contains(ids, id) })
		if backlinkIDs == nil {
			backlinkIDs = []string{}
		}
	}

	doc, member, err := readsAsMember(r, p.Document)
	if err != nil {
		return err
	}
	var data map[string]any
	if member {
		data, err = r.Present.Document(r.Ctx, doc, present.DocumentOptions{BacklinkIDs: backlinkIDs})
	} else {
		opts := p.PresentOptions(shareID, *h.deps.Files)
		opts.BacklinkIDs = backlinkIDs
		data, err = r.Present.PublicDocument(r.Ctx, p.Document, opts)
	}
	if err != nil {
		return err
	}
	var body any = data
	if apiVersion >= 2 {
		body = map[string]any{"document": data}
	}
	res := map[string]any{"data": body}
	if member {
		res["policies"] = policy.DocumentPolicies(r.Actor, []*policy.Document{doc})
	}
	return api.OK(r.E, res)
}

// cannotReadShare is whether the viewer of a share's search cannot read
// the shared collection, or else the shared document, as a member, so its
// results are presented in their public form.
func cannotReadShare(r *service.Request, p *shares.Public) (bool, error) {
	if r.Actor == nil {
		return true, nil
	}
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
	_, member, err := readsAsMember(r, p.Document)
	return !member, err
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
	ids := list.ToUniqueStringSlice(filter.Values(filter.Combine(s.filters), "documentId"))
	for _, id := range ids {
		subtrees[id] = []string{id}
	}
	recs, err := findFilterDocuments(r.E.App, ids, dbx.HashExp{"teamId": s.teamID})
	if err != nil {
		return err
	}
	return addSubtrees(r.E.App, recs, subtrees)
}

// shareScope is searchForTeam's scope for a share: the published,
// unarchived documents of the shared tree, in the share's team. The tree's
// ids are bound as one JSON array, as a large collection has more of them
// than SQLite allows parameters.
func (s *searchRequest) shareScope() query {
	ids := s.share.TreeIDs()
	if ids == nil {
		ids = []string{s.share.Share.GetString("documentId")}
	}

	// A list of strings always marshals.
	treeIDs, _ := json.Marshal(ids)
	return query{
		includeDrafts: true,
		access:        dbx.HashExp{"documents.teamId": s.teamID},
		where: []dbx.Expression{
			listable,
			isPublished,
			notArchived,
			dbx.NewExp("[[documents.id]] IN (SELECT [[value]] FROM json_each({:shareTreeIds}))", dbx.Params{"shareTreeIds": string(treeIDs)}),
		},
	}
}
