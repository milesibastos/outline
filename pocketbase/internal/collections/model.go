package collections

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"unicode"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/fractional"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

const (
	collectionsName = "collections"
	documentsName   = "documents"
	usersMembers    = "user_permissions"
	groupsMembers   = "group_permissions"

	// maxOwners is CollectionValidation.maxOwners.
	maxOwners = 5
)

// defaultSort is the sort of a new collection, the model's default.
var defaultSort = map[string]any{"field": "title", "direction": "asc"}

// Find is Collection.findByPk: id is a uuid or a "slug-urlId". Deleted
// collections are found only with withDeleted. It returns nil when there
// is no such collection.
func Find(app core.App, id string, withDeleted bool) (*core.Record, error) {
	uuidID, urlID := urls.ParseID(id)
	q := app.RecordQuery(collectionsName)
	switch {
	case uuidID != "":
		q.AndWhere(dbx.HashExp{"id": uuidID})
	case urlID != "":
		q.AndWhere(dbx.HashExp{"urlId": urlID})
	default:
		return nil, nil
	}
	if !withDeleted {
		q.AndWhere(dbx.HashExp{"deletedAt": ""})
	}
	rec := &core.Record{}
	if err := q.Limit(1).One(rec); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return rec, nil
}

// now returns the current time as PocketBase stores dates.
func now() types.DateTime { return types.NowDateTime() }

// syncContent keeps a collection's description (markdown) and content
// (ProseMirror) in step, like Collection.onBeforeSave: whichever changed is
// converted into the other.
func syncContent(ctx context.Context, conv content.Converter, c *core.Record, descriptionChanged, contentChanged bool) error {
	switch {
	case descriptionChanged && !contentChanged:
		if c.GetString("description") == "" {
			c.Set("content", nil)
			return nil
		}
		data, err := conv.MarkdownToProsemirror(ctx, c.GetString("description"))
		if err != nil {
			return err
		}
		c.Set("content", data)
	case contentChanged && !descriptionChanged:
		raw := c.GetString("content")
		if raw == "" || raw == "null" {
			c.Set("description", "")
			return nil
		}
		md, err := conv.ProsemirrorToMarkdown(ctx, content.Data(raw), "")
		if err != nil {
			return err
		}
		c.Set("description", md)
	case c.GetString("content") == "" || c.GetString("content") == "null":
		data, err := conv.MarkdownToProsemirror(ctx, c.GetString("description"))
		if err != nil {
			return err
		}
		c.Set("content", data)
	}
	return nil
}

// firstIndex returns the index of the team's first collection in sidebar
// order, or "".
func firstIndex(app core.App, teamID string) (string, error) {
	var index string
	err := app.DB().Select("index").From(collectionsName).
		Where(dbx.HashExp{"teamId": teamID, "deletedAt": ""}).
		AndWhere(dbx.NewExp("[[index]] != ''")).
		OrderBy("[[index]] ASC", "updatedAt DESC").Limit(1).Row(&index)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return index, err
}

// removeIndexCollision returns index, or a key just after it when another
// collection of the team already has it (server/utils/removeIndexCollision).
// SQLite compares text bytewise, like Postgres's collate "C".
func removeIndexCollision(app core.App, teamID, index, exceptID string) (string, error) {
	taken, err := app.CountRecords(collectionsName,
		dbx.HashExp{"teamId": teamID, "deletedAt": "", "index": index},
		dbx.Not(dbx.HashExp{"id": exceptID}))
	if err != nil || taken == 0 {
		return index, err
	}
	var next string
	err = app.DB().Select("index").From(collectionsName).
		Where(dbx.HashExp{"teamId": teamID, "deletedAt": ""}).
		AndWhere(dbx.NewExp("[[index]] > {:index}", dbx.Params{"index": index})).
		OrderBy("[[index]] ASC", "updatedAt DESC").Limit(1).Row(&next)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return fractional.Between(index, next)
}

// indexMissing gives every collection of the team without an index one, in
// name order after the previous collection's index, like
// collectionIndexing. It returns the indexes by collection id.
func indexMissing(app core.App, teamID string) (map[string]string, error) {
	var all []*core.Record
	if err := app.RecordQuery(collectionsName).AndWhere(dbx.HashExp{"teamId": teamID}).All(&all); err != nil {
		return nil, err
	}
	slices.SortStableFunc(all, func(a, b *core.Record) int { return naturalCompare(a.GetString("name"), b.GetString("name")) })
	out := map[string]string{}
	previous := ""
	for _, c := range all {
		index := c.GetString("index")
		if index == "" {
			var err error
			if index, err = fractional.Between(previous, ""); err != nil {
				return nil, err
			}
			if _, err := app.DB().Update(collectionsName, dbx.Params{"index": index}, dbx.HashExp{"id": c.Id}).Execute(); err != nil {
				return nil, err
			}
		}
		out[c.Id] = index
		previous = index
	}
	return out, nil
}

// lastCollectionCheck refuses to delete the team's last shared collection.
func lastCollectionCheck(app core.App, teamID string) error {
	total, err := app.CountRecords(collectionsName, dbx.HashExp{"teamId": teamID, "ownerId": "", "deletedAt": ""})
	if err != nil {
		return err
	}
	if total == 1 {
		return api.ValidationError("Cannot delete last collection")
	}
	return nil
}

// accessibleIDs is Collection.accessibleIds: the collections whose
// documents the user can read.
func accessibleIDs(app core.App, actor *policy.Actor) ([]string, error) {
	var ids []string
	permissionOpen := "c.permission != ''"
	if actor.IsGuest() {
		permissionOpen = "0"
	}
	err := app.DB().Select("c.id").Distinct(true).From(collectionsName + " c").
		Where(dbx.HashExp{"c.teamId": actor.TeamID(), "c.deletedAt": ""}).
		AndWhere(dbx.NewExp("(c.ownerId = '' OR c.ownerId = {:user})", dbx.Params{"user": actor.ID()})).
		AndWhere(dbx.NewExp("("+permissionOpen+` OR EXISTS (
			SELECT 1 FROM user_permissions m WHERE m.outlineCollectionId = c.id AND m.userId = {:user}
		) OR EXISTS (
			SELECT 1 FROM group_permissions gm
			JOIN groups g ON g.id = gm.groupId AND g.deletedAt = ''
			JOIN group_users gu ON gu.groupId = g.id AND gu.userId = {:user}
			WHERE gm.outlineCollectionId = c.id
		))`, dbx.Params{"user": actor.ID()})).
		Column(&ids)
	return ids, err
}

// AccessibleIDs exports accessibleIDs for the documents endpoints.
func AccessibleIDs(app core.App, actor *policy.Actor) ([]string, error) {
	return accessibleIDs(app, actor)
}

// validateOwners is validateOwnerIds: added owners must be active admins or
// members of the actor's workspace. It returns the de-duplicated ids.
func validateOwners(app core.App, actor *policy.Actor, ownerIDs, previous []string) ([]string, error) {
	ids := list.ToUniqueStringSlice(ownerIDs)
	if len(ids) > maxOwners {
		return nil, api.ValidationError("There can be at most %d owners", maxOwners)
	}
	var added []string
	for _, id := range ids {
		if !slices.Contains(previous, id) {
			added = append(added, id)
		}
	}
	if len(added) == 0 {
		return ids, nil
	}
	count, err := app.CountRecords("users",
		dbx.In("id", list.ToInterfaceSlice(added)...),
		dbx.HashExp{"teamId": actor.TeamID(), "suspendedAt": ""},
		dbx.In("role", policy.RoleAdmin, policy.RoleMember))
	if err != nil {
		return nil, err
	}
	if int(count) != len(added) {
		return nil, api.ValidationError("Owners must be active members or admins of the workspace")
	}
	return ids, nil
}

// ownerEvents records add_owner and remove_owner events for a change of
// ownerIds, like Collection.publishOwnerEvents.
func ownerEvents(before, after []string) []reqctx.EventOptions {
	var out []reqctx.EventOptions
	for _, id := range after {
		if !slices.Contains(before, id) {
			out = append(out, reqctx.EventOptions{Name: "add_owner", UserID: id})
		}
	}
	for _, id := range before {
		if !slices.Contains(after, id) {
			out = append(out, reqctx.EventOptions{Name: "remove_owner", UserID: id})
		}
	}
	return out
}

// newRecord returns a new record of an Outline collection with its column
// defaults.
func newRecord(app core.App, collection string) (*core.Record, error) {
	c, err := app.FindCachedCollectionByNameOrId(collection)
	if err != nil {
		return nil, err
	}
	return records.New(c), nil
}

// naturalCompare orders names like Intl.Collator with numeric and base
// sensitivity: case-insensitive, with digit runs compared as numbers. Empty
// names sort last.
func naturalCompare(a, b string) int {
	if a == "" || b == "" {
		return boolInt(a == "") - boolInt(b == "")
	}
	x, y := []rune(strings.ToLower(a)), []rune(strings.ToLower(b))
	for len(x) > 0 && len(y) > 0 {
		if unicode.IsDigit(x[0]) && unicode.IsDigit(y[0]) {
			i, j := digitRun(x), digitRun(y)
			nx, ny := strings.TrimLeft(string(x[:i]), "0"), strings.TrimLeft(string(y[:j]), "0")
			if len(nx) != len(ny) {
				return len(nx) - len(ny)
			}
			if c := strings.Compare(nx, ny); c != 0 {
				return c
			}
			x, y = x[i:], y[j:]
			continue
		}
		if x[0] != y[0] {
			return int(x[0]) - int(y[0])
		}
		x, y = x[1:], y[1:]
	}
	return len(x) - len(y)
}

func digitRun(r []rune) int {
	i := 0
	for i < len(r) && unicode.IsDigit(r[i]) {
		i++
	}
	return i
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
