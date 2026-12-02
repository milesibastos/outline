package groups

import (
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// groupMemberships is groupMemberships.list: the documents shared with the
// actor's groups (the group_permissions of documents), newest first.
// Documents that inherit access from a shared ancestor are left out, as the
// web app shows them under that ancestor, and so are archived and deleted
// documents and deleted groups.
func (h *handlers) groupMemberships(r *service.Request, b api.Body) error {
	groupID, err := b.OptionalUUID("groupId")
	if err != nil {
		return err
	}
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}

	cond := `gp.documentId != '' AND gp.sourceId = '' AND gp.deletedAt = ''
		AND NOT EXISTS (
			SELECT 1 FROM group_permissions sourced
			WHERE sourced.documentId = gp.documentId AND sourced.groupId = gp.groupId
				AND sourced.sourceId != '' AND sourced.deletedAt = '')`
	params := dbx.Params{"user": r.Actor.ID()}
	if groupID != "" {
		cond += " AND gp.groupId = {:group}"
		params["group"] = groupID
	}
	scope := func(q *dbx.SelectQuery) *dbx.SelectQuery {
		return q.From("group_permissions gp").
			InnerJoin("groups g", dbx.NewExp("g.id = gp.groupId AND g.deletedAt = ''")).
			InnerJoin("group_users gu", dbx.NewExp("gu.groupId = g.id AND gu.userId = {:user}", params)).
			InnerJoin("documents d", dbx.NewExp("d.id = gp.documentId AND d.archivedAt = '' AND d.deletedAt = ''")).
			AndWhere(dbx.NewExp(cond, params))
	}

	var memberships []*core.Record
	err = scope(r.E.App.RecordQuery("group_permissions").Select("gp.*")).
		OrderBy("gp.createdAt DESC", "gp.id ASC").
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).
		All(&memberships)
	if err != nil {
		return err
	}
	var total int
	if err := scope(r.E.App.DB().Select("count(*)")).Row(&total); err != nil {
		return err
	}

	docRecs, err := r.E.App.FindRecordsByIds("documents", fieldValues(memberships, "documentId"))
	if err != nil {
		return err
	}
	docs, err := policy.LoadDocuments(r.E.App, r.Actor, docRecs, false)
	if err != nil {
		return err
	}
	groupRecs, err := r.E.App.FindRecordsByIds(groupsName, uniqueValues(memberships, "groupId"))
	if err != nil {
		return err
	}
	groups, err := policy.LoadGroups(r.E.App, r.Actor, groupRecs)
	if err != nil {
		return err
	}

	presentedGroups, err := present.Groups(r.E.App, groupRecs)
	if err != nil {
		return err
	}
	presentedDocs, err := r.Present.Documents(r.Ctx, docs, present.DocumentOptions{})
	if err != nil {
		return err
	}
	presentedMemberships := make([]any, len(memberships))
	// GroupMembership has no abilities, so its policies are empty.
	policies := policy.DocumentPolicies(r.Actor, docs)
	for i, m := range memberships {
		presentedMemberships[i] = present.GroupMembership(m)
		policies = append(policies, policy.Policy{ID: m.Id, Abilities: map[string]policy.Ability{}})
	}
	policies = append(policies, policy.GroupPolicies(r.Actor, groups)...)

	return api.OK(r.E, map[string]any{
		"pagination": page.Page(total),
		"data": map[string]any{
			"groups":           presentedGroups,
			"groupMemberships": presentedMemberships,
			"documents":        presentedDocs,
		},
		"policies": policies,
	})
}

func uniqueValues(recs []*core.Record, field string) []string {
	return list.ToUniqueStringSlice(fieldValues(recs, field))
}
