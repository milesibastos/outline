package policy

import "github.com/pocketbase/dbx"

// AccessibleCollections is the condition of Collection.accessibleIds on the
// collections table (unaliased): the team's live collections whose
// documents the actor can read. Guests only see collections they are a
// member of. Use it in a where clause instead of loading the ids.
func AccessibleCollections(actor *Actor) dbx.Expression {
	open := "[[collections.permission]] != ''"
	if actor.IsGuest() {
		open = "0"
	}
	return dbx.And(
		dbx.HashExp{"collections.teamId": actor.TeamID(), "collections.deletedAt": ""},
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
