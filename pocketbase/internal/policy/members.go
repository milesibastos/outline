package policy

import (
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

// MemberUserIDs is Document.membershipUserIds and
// Collection.membershipUserIds: the users with a membership of the record
// with the permission, directly or through a group, each once. key is the
// membership column that points at the record (outlineCollectionId or
// documentId).
func MemberUserIDs(app core.App, key, id, permission string) ([]string, error) {
	var ids []string
	err := app.DB().NewQuery(`
		SELECT m.userId FROM user_permissions m
		WHERE m.` + key + ` = {:id} AND m.permission = {:permission}
		UNION
		SELECT gu.userId FROM group_permissions m
		JOIN groups g ON g.id = m.groupId AND g.deletedAt = ''
		JOIN group_users gu ON gu.groupId = g.id
		WHERE m.` + key + ` = {:id} AND m.permission = {:permission} AND m.deletedAt = ''`).
		Bind(dbx.Params{"id": id, "permission": permission}).Column(&ids)
	return ids, err
}
