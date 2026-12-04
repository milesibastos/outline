package policy

import (
	"fmt"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// MemberUserIDs is Document.membershipUserIds and
// Collection.membershipUserIds: the users with a membership of the record
// with the permission (any permission when it is ""), directly or through a
// group, each once. key is the membership column that points at the record
// (outlineCollectionId or documentId); any other key is an error, as it is
// written into the query.
func MemberUserIDs(app core.App, key, id, permission string) ([]string, error) {
	if key != "outlineCollectionId" && key != "documentId" {
		return nil, fmt.Errorf("policy: no membership column %q", key)
	}
	match := "m." + key + " = {:id} AND ({:permission} = '' OR m.permission = {:permission})"
	var ids []string
	err := app.DB().NewQuery(`
		SELECT m.userId FROM user_permissions m
		WHERE ` + match + `
		UNION
		SELECT gu.userId FROM group_permissions m
		JOIN groups g ON g.id = m.groupId AND g.deletedAt = ''
		JOIN group_users gu ON gu.groupId = g.id
		WHERE ` + match + ` AND m.deletedAt = ''`).
		Bind(dbx.Params{"id": id, "permission": permission}).Column(&ids)
	return ids, err
}
