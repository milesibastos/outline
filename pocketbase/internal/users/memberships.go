package users

import (
	"regexp"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

const membershipsName = "user_permissions"

// indexRe is ValidateIndex: printable ASCII.
var indexRe = regexp.MustCompile(`^[\x20-\x7E]+$`)

// --- userMemberships.list --------------------------------------------------

// listMemberships returns the documents shared with the actor directly:
// documents that inherit access from a shared ancestor are shown nested
// under it, not as roots of their own.
func (h *handlers) listMemberships(r *service.Request, b api.Body) error {
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	app := r.E.App
	var ms []*core.Record
	err = app.RecordQuery(membershipsName).
		InnerJoin("documents d", dbx.NewExp("d.id = [[user_permissions.documentId]] AND d.archivedAt = '' AND d.deletedAt = ''")).
		AndWhere(dbx.HashExp{"user_permissions.userId": r.Actor.ID(), "user_permissions.sourceId": ""}).
		AndWhere(dbx.NewExp(`[[user_permissions.documentId]] != '' AND NOT EXISTS (
			SELECT 1 FROM user_permissions sourced
			WHERE sourced.documentId = [[user_permissions.documentId]]
				AND sourced.userId = [[user_permissions.userId]]
				AND sourced.sourceId != ''
		)`)).
		// Postgres sorts NULL indexes last.
		OrderBy("[[user_permissions.index]] = '' ASC", "[[user_permissions.index]] ASC", "[[user_permissions.updatedAt]] DESC").
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).All(&ms)
	if err != nil {
		return err
	}

	ids := make([]any, len(ms))
	for i, m := range ms {
		ids[i] = m.GetString("documentId")
	}
	var recs []*core.Record
	if len(ids) > 0 {
		err = app.RecordQuery("documents").AndWhere(dbx.In("id", ids...)).AndWhere(dbx.HashExp{"deletedAt": ""}).All(&recs)
		if err != nil {
			return err
		}
	}
	docs, err := policy.LoadDocuments(app, r.Actor, recs, false)
	if err != nil {
		return err
	}
	presented, err := r.Present.Documents(r.Ctx, docs, present.DocumentOptions{})
	if err != nil {
		return err
	}
	memberships := make([]map[string]any, len(ms))
	for i, m := range ms {
		memberships[i] = present.Membership(m)
	}
	return api.OK(r.E, map[string]any{
		"pagination": page.Info(),
		"data":       map[string]any{"memberships": memberships, "documents": presented},
		"policies": append(policy.DocumentPolicies(r.Actor, docs),
			policy.MembershipPolicies(r.Actor, ms, r.Actor.User)...),
	})
}

// --- userMemberships.update ------------------------------------------------

func (h *handlers) updateMembership(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	index, err := b.Required("index")
	if err != nil {
		return err
	}
	if !indexRe.MatchString(index) {
		return api.ValidationError("index: Must be between x20 to x7E ASCII")
	}
	var m, member *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if m, err = tx.FindRecordById(membershipsName, id); err != nil {
			return api.NotFoundError()
		}
		if member, err = tx.FindRecordById(collectionName, m.GetString("userId")); err != nil {
			return api.NotFoundError()
		}
		if !policy.CanManageMembership(r.Actor, m, member) {
			return api.AuthorizationError()
		}
		m.Set("index", index)
		// Saved as membership.save, then audited with a userMemberships.update
		// event of its own.
		if err := tx.SaveWithContext(reqctx.WithoutEvent(r.Ctx), m); err != nil {
			return err
		}
		ctx := r.Audited(reqctx.EventOptions{Namespace: "userMemberships", Data: map[string]any{"index": index}})
		return events.Record(ctx, tx, h.deps.Events, m, "update", nil)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"data":     present.Membership(m),
		"policies": policy.MembershipPolicies(r.Actor, []*core.Record{m}, member),
	})
}
