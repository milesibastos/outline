package policy

import (
	"slices"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// This file ports server/utils/permissions.ts.

// DocumentPermission is getDocumentPermission: the user's highest
// permission on the document through its collection and through their user
// or group memberships of the document, leaving out skipMembershipID, or
// "" when they have none.
func DocumentPermission(app core.App, user, doc *core.Record, skipMembershipID string) (string, error) {
	d, err := LoadDocument(app, NewActor(user, nil), doc)
	if err != nil {
		return "", err
	}
	best := ""
	if c := d.Collection; c != nil {
		viaCollection := c.GetString("permission")
		for _, m := range c.Memberships {
			viaCollection = higherPermission(viaCollection, m.Permission)
		}

		// The collection gives read, or read_write for anything higher.
		switch viaCollection {
		case "", PermissionRead:
			best = viaCollection
		default:
			best = PermissionReadWrite
		}
	}
	for _, m := range d.Memberships {
		if m.ID != skipMembershipID {
			best = higherPermission(best, m.Permission)
		}
	}
	return best, nil
}

// IsElevatedPermission is isElevatedPermission: whether permission gives
// the user more access to the document than they have without the
// skipMembershipID membership. Like Node, any permission elevates a user
// who has none.
func IsElevatedPermission(app core.App, user, doc *core.Record, permission, skipMembershipID string) (bool, error) {
	existing, err := DocumentPermission(app, user, doc, skipMembershipID)
	if err != nil {
		return false, err
	}
	if existing == "" {
		return true, nil
	}
	return permissionRank(existing) < permissionRank(permission), nil
}

// permissionRank orders permissions as DocumentPermissionPriority and
// CollectionPermissionPriority do. No permission ranks lowest.
func permissionRank(permission string) int {
	return slices.Index(Permissions, permission)
}

func higherPermission(a, b string) string {
	if permissionRank(b) > permissionRank(a) {
		return b
	}
	return a
}
