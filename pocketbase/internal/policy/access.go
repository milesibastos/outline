package policy

import (
	"database/sql"
	"errors"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// AccessibleCollections is the condition of Collection.accessibleIds on the
// collections table (unaliased): the team's collections whose documents the
// actor can read, deleted ones included only withDeleted (paranoid: false).
// Guests only see collections they are a member of. Use it in a where
// clause instead of loading the ids.
func AccessibleCollections(actor *Actor, withDeleted bool) dbx.Expression {
	open := "[[collections.permission]] != ''"
	if actor.IsGuest() {
		open = "0"
	}
	scope := dbx.HashExp{"collections.teamId": actor.TeamID()}
	if !withDeleted {
		scope["collections.deletedAt"] = ""
	}
	return dbx.And(
		scope,
		dbx.NewExp(`([[collections.ownerId]] = '' OR [[collections.ownerId]] = {:accessUser})
			AND (`+open+` OR EXISTS (
				SELECT 1 FROM user_permissions m
				WHERE m.outlineCollectionId = [[collections.id]] AND m.userId = {:accessUser}
			) OR EXISTS (
				SELECT 1 FROM group_permissions gm
				JOIN groups g ON g.id = gm.groupId AND g.deletedAt = ''
				JOIN group_users gu ON gu.groupId = g.id AND gu.userId = {:accessUser}
				WHERE gm.outlineCollectionId = [[collections.id]] AND gm.deletedAt = ''
			))`, dbx.Params{"accessUser": actor.ID()}),
	)
}

// MembershipDocuments is Document.membershipWhere on the documents table:
// the documents the user has a direct or group membership on.
func MembershipDocuments(userID string) dbx.Expression {
	return dbx.NewExp(`[[documents.id]] IN (
		SELECT up.documentId FROM user_permissions up WHERE up.userId = {:memberUser} AND up.documentId != ''
		UNION ALL
		SELECT gp.documentId FROM group_permissions gp
		JOIN groups g ON g.id = gp.groupId AND g.deletedAt = ''
		JOIN group_users gu ON gu.groupId = gp.groupId AND gu.userId = {:memberUser}
		WHERE gp.documentId != '' AND gp.deletedAt = ''
	)`, dbx.Params{"memberUser": userID})
}

// VisibleDrafts is the condition Document.withAccess adds with includeDrafts:
// published documents, and drafts only to their creator or members.
func VisibleDrafts(userID string) dbx.Expression {
	return dbx.Or(
		dbx.NewExp("[[documents.publishedAt]] != ''"),
		dbx.HashExp{"documents.createdById": userID},
		MembershipDocuments(userID),
	)
}

// AccessibleDocuments is Document.accessibleWhere on the documents table:
// the documents the actor can read, the list form of the read policy.
// withDeleted keeps documents of deleted collections.
func AccessibleDocuments(actor *Actor, withDeleted bool) dbx.Expression {
	return dbx.And(
		dbx.HashExp{"documents.teamId": actor.TeamID()},
		dbx.Or(
			inCollections{AccessibleCollections(actor, withDeleted)},
			MembershipDocuments(actor.ID()),
			dbx.NewExp("[[documents.outlineCollectionId]] = '' AND [[documents.createdById]] = {:accessUser}", dbx.Params{"accessUser": actor.ID()}),
		),
	)
}

// FirstCollection is Collection.findFirstCollectionForUser: the first
// collection in the actor's sidebar (by index, unindexed ones last, then
// the most recently updated), personal collections left out. It is nil
// when the actor has none.
func FirstCollection(app core.App, actor *Actor) (*core.Record, error) {
	collection := &core.Record{}
	err := app.RecordQuery("collections").
		AndWhere(dbx.HashExp{"collections.ownerId": ""}).
		AndWhere(AccessibleCollections(actor, false)).
		OrderBy("[[collections.index]] = '' ASC", "[[collections.index]] ASC", "[[collections.updatedAt]] DESC").
		Limit(1).One(collection)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return collection, err
}

// inCollections matches documents whose collection matches a condition on
// the collections table.
type inCollections struct{ where dbx.Expression }

// Build is the IN condition with the collections subquery.
func (e inCollections) Build(db *dbx.DB, params dbx.Params) string {
	return "[[documents.outlineCollectionId]] IN (SELECT [[collections.id]] FROM {{collections}} WHERE " + e.where.Build(db, params) + ")"
}
