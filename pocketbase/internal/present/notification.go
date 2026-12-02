package present

import (
	"context"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// Notifications is presentNotification for each notification. It loads
// what the Notification default scope includes, one query per kind: the
// actor, the group and the access request, and the document when it is
// published and not deleted, presented for the viewer (actor). Records
// that are missing or deleted are left out of the response, as undefined
// associations are in Node.
func (p *Presenter) Notifications(ctx context.Context, actor *policy.Actor, ns []*core.Record) ([]map[string]any, error) {
	ids := func(field string) []string {
		out := make([]string, len(ns))
		for i, n := range ns {
			out[i] = n.GetString(field)
		}
		return out
	}
	users, err := liveByID(p.App, "users", ids("actorId"))
	if err != nil {
		return nil, err
	}
	groupRecs, err := liveByID(p.App, "groups", ids("groupId"))
	if err != nil {
		return nil, err
	}
	requests, err := ByID(p.App, "access_requests", ids("accessRequestId"))
	if err != nil {
		return nil, err
	}
	documents, err := p.notificationDocuments(ctx, actor, ids("documentId"))
	if err != nil {
		return nil, err
	}
	groupList := make([]*core.Record, 0, len(groupRecs))
	for _, g := range groupRecs {
		groupList = append(groupList, g)
	}
	presentedGroups, err := Groups(p.App, groupList)
	if err != nil {
		return nil, err
	}
	groups := make(map[string]any, len(groupList))
	for i, g := range groupList {
		groups[g.Id] = presentedGroups[i]
	}

	out := make([]map[string]any, len(ns))
	for i, n := range ns {
		res := map[string]any{
			"id":              n.Id,
			"viewedAt":        Time(n.GetDateTime("viewedAt")),
			"accessRequestId": Nullable(n.GetString("accessRequestId")),
			"archivedAt":      Time(n.GetDateTime("archivedAt")),
			"createdAt":       Time(n.GetDateTime("createdAt")),
			"event":           n.GetString("event"),
			"userId":          n.GetString("userId"),
			"actorId":         Nullable(n.GetString("actorId")),
			"commentId":       Nullable(n.GetString("commentId")),
			"documentId":      Nullable(n.GetString("documentId")),
			"revisionId":      Nullable(n.GetString("revisionId")),
			"collectionId":    Nullable(n.GetString("outlineCollectionId")),
			"groupId":         Nullable(n.GetString("groupId")),
			"fileOperationId": Nullable(n.GetString("fileOperationId")),
			"data":            JSON(n, "data"),
		}
		if r := requests[n.GetString("accessRequestId")]; r != nil {
			res["accessRequestStatus"] = r.GetString("status")
		}
		if u := users[n.GetString("actorId")]; u != nil {
			res["actor"] = User(u)
		}
		if d := documents[n.GetString("documentId")]; d != nil {
			res["document"] = d
		}
		if g := groups[n.GetString("groupId")]; g != nil {
			res["group"] = g
		}
		out[i] = res
	}
	return out, nil
}

// notificationDocuments presents the published, live documents among ids
// (the Document default scope: not drafts, templates or trial imports), by
// id.
func (p *Presenter) notificationDocuments(ctx context.Context, actor *policy.Actor, ids []string) (map[string]any, error) {
	recs, err := liveByID(p.App, "documents", ids)
	if err != nil {
		return nil, err
	}
	var live []*core.Record
	for _, d := range recs {
		if !d.GetDateTime("publishedAt").IsZero() && !d.GetBool("template") && !isTrialImport(d) {
			live = append(live, d)
		}
	}
	out := map[string]any{}
	if len(live) == 0 {
		return out, nil
	}
	docs, err := policy.LoadDocuments(p.App, actor, live, false)
	if err != nil {
		return nil, err
	}
	presented, err := p.Documents(ctx, docs, DocumentOptions{})
	if err != nil {
		return nil, err
	}
	for i, d := range docs {
		out[d.Id] = presented[i]
	}
	return out, nil
}

// isTrialImport is a document imported during a trial, which the
// Document default scope leaves out.
func isTrialImport(d *core.Record) bool {
	var meta map[string]any
	_ = d.UnmarshalJSONField("sourceMetadata", &meta)
	return meta["trial"] != nil
}

// liveByID is ByID without soft-deleted records (Sequelize's paranoid
// default).
func liveByID(app core.App, collection string, ids []string) (map[string]*core.Record, error) {
	recs, err := ByID(app, collection, ids)
	for id, r := range recs {
		if !r.GetDateTime("deletedAt").IsZero() {
			delete(recs, id)
		}
	}
	return recs, err
}

// Subscription is presentSubscription.
func Subscription(s *core.Record) map[string]any {
	return map[string]any{
		"id":           s.Id,
		"userId":       s.GetString("userId"),
		"documentId":   Nullable(s.GetString("documentId")),
		"collectionId": Nullable(s.GetString("outlineCollectionId")),
		"event":        s.GetString("event"),
		"createdAt":    Time(s.GetDateTime("createdAt")),
		"updatedAt":    Time(s.GetDateTime("updatedAt")),
	}
}
